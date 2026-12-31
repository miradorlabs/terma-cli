package delivery

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const maxInt64Float = 1 << 63

func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '\\' && b != '"' {
				i++
				continue
			}
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			switch b {
			case '\\', '"':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&0x0f])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, "\ufffd"...)
			i += size
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, `\u202`...)
			dst = append(dst, hex[r&0x0f])
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

func appendStringAttr(dst []byte, key, val string) []byte {
	dst = append(dst, `{"key":`...)
	dst = appendJSONString(dst, key)
	dst = append(dst, `,"value":{"stringValue":`...)
	dst = appendJSONString(dst, val)
	return append(dst, `}}`...)
}

func appendSortedAttrs(dst []byte, attrs map[string]any, keyBuf *[]string) ([]byte, error) {
	if len(attrs) == 0 {
		return dst, nil
	}
	base := len(*keyBuf)
	for k := range attrs {
		*keyBuf = append(*keyBuf, k)
	}
	keys := (*keyBuf)[base:]
	slices.Sort(keys)
	var err error
	for i, k := range keys {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, `{"key":`...)
		dst = appendJSONString(dst, k)
		dst = append(dst, `,"value":`...)
		if dst, err = appendOTLPValue(dst, attrs[k], keyBuf); err != nil {
			*keyBuf = (*keyBuf)[:base]
			return nil, err
		}
		dst = append(dst, '}')
	}
	*keyBuf = (*keyBuf)[:base]
	return dst, nil
}

func appendOTLPValue(dst []byte, v any, keyBuf *[]string) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return append(dst, "{}"...), nil
	case string:
		dst = append(dst, `{"stringValue":`...)
		dst = appendJSONString(dst, x)
		return append(dst, '}'), nil
	case bool:
		if x {
			return append(dst, `{"boolValue":true}`...), nil
		}
		return append(dst, `{"boolValue":false}`...), nil
	case int:
		dst = append(dst, `{"intValue":"`...)
		dst = strconv.AppendInt(dst, int64(x), 10)
		return append(dst, `"}`...), nil
	case int64:
		dst = append(dst, `{"intValue":"`...)
		dst = strconv.AppendInt(dst, x, 10)
		return append(dst, `"}`...), nil
	case float64:
		if x >= math.MinInt64 && x < maxInt64Float && x == float64(int64(x)) {
			dst = append(dst, `{"intValue":"`...)
			dst = strconv.AppendInt(dst, int64(x), 10)
			return append(dst, `"}`...), nil
		}
		dst = append(dst, `{"doubleValue":`...)
		b, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		dst = append(dst, b...)
		return append(dst, '}'), nil
	case []any:
		return appendOTLPArray(dst, x, keyBuf)
	case []string:
		return appendOTLPArray(dst, x, keyBuf)
	case []map[string]any:
		return appendOTLPArray(dst, x, keyBuf)
	case map[string]any:
		dst = append(dst, `{"kvlistValue":{"values":[`...)
		var err error
		if dst, err = appendSortedAttrs(dst, x, keyBuf); err != nil {
			return nil, err
		}
		return append(dst, `]}}`...), nil
	default:
		dst = append(dst, `{"stringValue":`...)
		dst = appendJSONString(dst, fmt.Sprint(v))
		return append(dst, '}'), nil
	}
}

func appendOTLPArray[T any](dst []byte, items []T, keyBuf *[]string) ([]byte, error) {
	dst = append(dst, `{"arrayValue":{"values":[`...)
	var err error
	for i, item := range items {
		if i > 0 {
			dst = append(dst, ',')
		}
		if dst, err = appendOTLPValue(dst, item, keyBuf); err != nil {
			return nil, err
		}
	}
	return append(dst, `]}}`...), nil
}

func HookLogs(projectID string, events ...spool.Event) (*logspb.LogsData, error) {
	sender := otlpSender{ProjectID: projectID}
	body, err := sender.encodeLogs(events)
	if err != nil {
		return nil, err
	}
	logs := new(logspb.LogsData)
	return logs, protojson.Unmarshal(body, logs)
}

func (o *otlpSender) encodeLogs(events []spool.Event) ([]byte, error) {
	buf := make([]byte, 0, len(events)*512+512)
	keyBuf := make([]string, 0, 64)
	buf = append(buf, `{"resourceLogs":[{"resource":{"attributes":[`...)
	buf = appendStringAttr(buf, semconv.ServiceNameKey, serviceName)
	buf = append(buf, ',')
	buf = appendStringAttr(buf, semconv.ServiceVersionKey, o.Version)
	buf = append(buf, ',')
	buf = appendStringAttr(buf, semconv.MiradorProjectIDKey, o.ProjectID)
	buf = append(buf, ',')
	buf = appendStringAttr(buf, semconv.TermaSchemaVersionKey, semconv.SchemaVersion)
	if o.UserID != "" {
		buf = append(buf, ',')
		buf = appendStringAttr(buf, semconv.TermaUserIDKey, o.UserID)
	}
	buf = append(buf, `]},"scopeLogs":[{"scope":{"name":`...)
	buf = appendJSONString(buf, serviceName)
	buf = append(buf, `,"version":`...)
	buf = appendJSONString(buf, o.Version)
	buf = append(buf, `},"logRecords":[`...)
	var err error
	for i, e := range events {
		if i > 0 {
			buf = append(buf, ',')
		}
		ns := e.Time.UnixNano()
		buf = append(buf, `{"timeUnixNano":"`...)
		buf = strconv.AppendInt(buf, ns, 10)
		buf = append(buf, `","observedTimeUnixNano":"`...)
		buf = strconv.AppendInt(buf, ns, 10)
		buf = append(buf, `","severityNumber":`...)
		buf = strconv.AppendInt(buf, severityInfo, 10)
		buf = append(buf, `,"severityText":"`+severityText+`","eventName":`...)
		buf = appendJSONString(buf, e.Name)
		buf = append(buf, `,"body":{"stringValue":`...)
		buf = appendJSONString(buf, e.Name)
		buf = append(buf, `},"attributes":[`...)
		hasAttr := false
		if e.SessionID != "" {
			buf = appendStringAttr(buf, semconv.SessionIDKey, e.SessionID)
			hasAttr = true
		}
		if len(e.Attrs) > 0 {
			if hasAttr {
				buf = append(buf, ',')
			}
			if buf, err = appendSortedAttrs(buf, e.Attrs, &keyBuf); err != nil {
				return nil, err
			}
		}
		buf = append(buf, ']')
		if spool.ValidTraceID(e.TraceID) {
			buf = append(buf, `,"traceId":`...)
			buf = appendJSONString(buf, e.TraceID)
		}
		buf = append(buf, '}')
	}
	buf = append(buf, `]}]}]}`...)
	return buf, nil
}

func requestSize(e spool.Event) int {
	body, _ := new(otlpSender).encodeLogs(wire([]spool.Event{e}))
	return len(body)
}
