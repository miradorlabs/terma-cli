package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type otlpSender struct {
	Endpoint    string
	APIKey      string
	ProjectID   string
	NameProject bool
	Version     string
	UserID      string
	HTTP        *http.Client
}

const (
	otlpLogsPath = "/v1/logs"
	serviceName  = "terma-cli"
	sendTimeout  = 15 * time.Second
	severityInfo = 9
	severityText = "INFO"
)

type otlpAttr struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpValue struct {
	String *string     `json:"stringValue,omitempty"`
	Int    *string     `json:"intValue,omitempty"`
	Double *float64    `json:"doubleValue,omitempty"`
	Bool   *bool       `json:"boolValue,omitempty"`
	Array  *otlpValues `json:"arrayValue,omitempty"`
	KVList *otlpKVList `json:"kvlistValue,omitempty"`
}

type otlpValues struct {
	Values []otlpValue `json:"values"`
}

type otlpKVList struct {
	Values []otlpAttr `json:"values"`
}

func attrOf(key string, v any) otlpAttr {
	return otlpAttr{Key: key, Value: valueOf(v)}
}

func attrsOf(attrs map[string]any) []otlpAttr {
	out := make([]otlpAttr, 0, len(attrs))
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		out = append(out, attrOf(k, attrs[k]))
	}
	return out
}

func valueOf(v any) otlpValue {
	var a otlpValue
	switch x := v.(type) {
	case nil:
	case string:
		a.String = &x
	case bool:
		a.Bool = &x
	case int:
		s := strconv.Itoa(x)
		a.Int = &s
	case int64:
		s := strconv.FormatInt(x, 10)
		a.Int = &s
	case float64:
		if x == float64(int64(x)) {
			s := strconv.FormatInt(int64(x), 10)
			a.Int = &s
		} else {
			a.Double = &x
		}
	case []any:
		a.Array = arrayOf(x)
	case []string:
		a.Array = arrayOf(x)
	case []map[string]any:
		a.Array = arrayOf(x)
	case map[string]any:
		a.KVList = &otlpKVList{Values: attrsOf(x)}
	default:
		s := fmt.Sprint(v)
		a.String = &s
	}
	return a
}

func arrayOf[T any](items []T) *otlpValues {
	values := make([]otlpValue, 0, len(items))
	for _, item := range items {
		values = append(values, valueOf(item))
	}
	return &otlpValues{Values: values}
}

func newHTTPClient() *http.Client {
	var transport http.RoundTripper
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = t.Clone()
	}
	return &http.Client{
		Timeout:   sendTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return fmt.Errorf("refusing to follow redirect to %s: the OTLP endpoint does not redirect log exports", req.URL.Redacted())
		},
	}
}

func (o *otlpSender) Send(ctx context.Context, events []spool.Event) ([]spool.Event, error) {
	return nil, o.send(ctx, events)
}

func (o *otlpSender) send(ctx context.Context, events []spool.Event) error {
	if o.Endpoint == "" || o.APIKey == "" {
		return fmt.Errorf("spool flush needs an OTLP endpoint and a sign-in — run `terma setup`")
	}
	records := make([]map[string]any, 0, len(events))
	for _, e := range events {
		attrs := attrsOf(e.Attrs)
		if e.SessionID != "" {
			attrs = append([]otlpAttr{attrOf(semconv.SessionIDKey, e.SessionID)}, attrs...)
		}
		ns := strconv.FormatInt(e.Time.UnixNano(), 10)
		record := map[string]any{
			"timeUnixNano":         ns,
			"observedTimeUnixNano": ns,
			"severityNumber":       severityInfo,
			"severityText":         severityText,
			"eventName":            e.Name,
			"body":                 map[string]string{"stringValue": e.Name},
			"attributes":           attrs,
		}
		if spool.ValidTraceID(e.TraceID) {
			record["traceId"] = e.TraceID
		}
		records = append(records, record)
	}
	resource := []otlpAttr{
		attrOf(semconv.ServiceNameKey, serviceName),
		attrOf(semconv.ServiceVersionKey, o.Version),
		attrOf(semconv.MiradorProjectIDKey, o.ProjectID),
		attrOf(semconv.TermaSchemaVersionKey, semconv.SchemaVersion),
	}
	if o.UserID != "" {
		resource = append(resource, attrOf(semconv.TermaUserIDKey, o.UserID))
	}
	payload := map[string]any{
		"resourceLogs": []map[string]any{{
			"resource": map[string]any{"attributes": resource},
			"scopeLogs": []map[string]any{{
				"scope":      map[string]string{"name": serviceName, "version": o.Version},
				"logRecords": records,
			}},
		}},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	client := o.HTTP
	if client == nil {
		client = newHTTPClient()
		defer client.CloseIdleConnections()
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.Endpoint+otlpLogsPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+o.APIKey)
	if o.NameProject {
		req.Header.Set(sendas.ProjectHeader, o.ProjectID)
	}
	req.Header.Set("User-Agent", serviceName+"/"+o.Version)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		detail := bytes.TrimSpace(body)
		if len(detail) > 512 {
			detail = detail[:512]
		}
		return &IngestError{Status: resp.StatusCode, Detail: string(detail), Reason: sendas.Reason(body)}
	}
	return nil
}

type IngestError struct {
	Status int
	Detail string
	Reason string
}

func (e *IngestError) Error() string {
	return fmt.Sprintf("otlp ingest returned %d: %s", e.Status, e.Detail)
}

func (e *IngestError) Retired() bool { return e.Reason == sendas.ReasonSignInRetired }

func (e *IngestError) KeyRefused() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}
