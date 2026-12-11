package history

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	truncatedSuffix  = "…[truncated]"
	truncateLeafKeep = 32
)

var truncateExemptKeys = map[string]bool{
	"session.id":                      true,
	"gen_ai.conversation.id":          true,
	"event.name":                      true,
	semconv.MiradorProjectIDKey:       true,
	semconv.TermaSessionHistoricalKey: true,
	semconv.TermaRecordTruncatedKey:   true,
}

type truncLeaf struct {
	path   string
	isJSON bool
	get    func() string
	set    func(string)
}

func fitLogRecord(rl *logspb.ResourceLogs, sl *logspb.ScopeLogs, lr *logspb.LogRecord, maxBytes int) (*logspb.LogRecord, bool) {
	c := proto.CloneOf(lr)
	c.Attributes = stampTruncated(c.Attributes)
	env := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  rl.GetResource(),
		SchemaUrl: rl.GetSchemaUrl(),
		ScopeLogs: []*logspb.ScopeLogs{{Scope: sl.GetScope(), SchemaUrl: sl.GetSchemaUrl(), LogRecords: []*logspb.LogRecord{c}}},
	}}}
	var leaves []truncLeaf
	if c.Body != nil {
		leaves = collectValueLeaves(leaves, "body", c.Body)
	}
	leaves = collectAttrLeaves(leaves, "attr", c.Attributes)
	if !shrinkLeaves(env, leaves, maxBytes) {
		return nil, false
	}
	return c, true
}

func fitTraceSpan(rs *tracepb.ResourceSpans, ss *tracepb.ScopeSpans, sp *tracepb.Span, maxBytes int) (*tracepb.Span, bool) {
	c := proto.CloneOf(sp)
	c.Attributes = stampTruncated(c.Attributes)
	env := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   rs.GetResource(),
		SchemaUrl:  rs.GetSchemaUrl(),
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: ss.GetScope(), SchemaUrl: ss.GetSchemaUrl(), Spans: []*tracepb.Span{c}}},
	}}}
	leaves := []truncLeaf{{
		path:   "name",
		isJSON: looksJSON(c.Name),
		get:    func() string { return c.Name },
		set:    func(v string) { c.Name = v },
	}}
	leaves = collectAttrLeaves(leaves, "attr", c.Attributes)
	for i, ev := range c.Events {
		leaves = collectAttrLeaves(leaves, "event."+strconv.Itoa(i), ev.Attributes)
	}
	if !shrinkLeaves(env, leaves, maxBytes) {
		return nil, false
	}
	return c, true
}

func stampTruncated(attrs []*commonpb.KeyValue) []*commonpb.KeyValue {
	v := &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}
	for _, kv := range attrs {
		if kv.GetKey() == semconv.TermaRecordTruncatedKey {
			kv.Value = v
			return attrs
		}
	}
	return append(attrs, &commonpb.KeyValue{Key: semconv.TermaRecordTruncatedKey, Value: v})
}

func collectAttrLeaves(leaves []truncLeaf, prefix string, attrs []*commonpb.KeyValue) []truncLeaf {
	for _, kv := range attrs {
		if kv.GetValue() == nil || truncateExemptKeys[kv.GetKey()] {
			continue
		}
		leaves = collectValueLeaves(leaves, prefix+"/"+kv.GetKey(), kv.Value)
	}
	return leaves
}

func collectValueLeaves(leaves []truncLeaf, path string, v *commonpb.AnyValue) []truncLeaf {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		leaves = append(leaves, truncLeaf{
			path:   path,
			isJSON: looksJSON(x.StringValue),
			get:    func() string { return x.StringValue },
			set:    func(s string) { x.StringValue = s },
		})
	case *commonpb.AnyValue_ArrayValue:
		for i, e := range x.ArrayValue.GetValues() {
			if e != nil {
				leaves = collectValueLeaves(leaves, path+"["+strconv.Itoa(i)+"]", e)
			}
		}
	case *commonpb.AnyValue_KvlistValue:
		for _, kv := range x.KvlistValue.GetValues() {
			if kv.GetValue() != nil {
				leaves = collectValueLeaves(leaves, path+"/"+kv.GetKey(), kv.Value)
			}
		}
	}
	return leaves
}

func looksJSON(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || (t[0] != '{' && t[0] != '[') {
		return false
	}
	return json.Valid([]byte(t))
}

func shrinkLeaves(env proto.Message, leaves []truncLeaf, maxBytes int) bool {
	size := proto.Size(env)
	if size <= maxBytes {
		return true
	}
	lens := make([]int, len(leaves))
	for i, l := range leaves {
		lens[i] = len(l.get())
	}
	order := make([]int, len(leaves))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		la, lb := leaves[a], leaves[b]
		if la.isJSON != lb.isJSON {
			if !la.isJSON {
				return -1
			}
			return 1
		}
		if lens[a] != lens[b] {
			if lens[a] > lens[b] {
				return -1
			}
			return 1
		}
		if c := strings.Compare(la.path, lb.path); c != 0 {
			return c
		}
		return a - b
	})
	for _, idx := range order {
		l := leaves[idx]
		cur := l.get()
		if len(cur) <= truncateLeafKeep+len(truncatedSuffix) {
			continue
		}
		excess := size - maxBytes
		keep := max(truncateLeafKeep, len(cur)-excess-len(truncatedSuffix))
		if keep >= len(cur) {
			continue
		}
		l.set(cutUTF8(cur, keep) + truncatedSuffix)
		size = proto.Size(env)
		if size <= maxBytes {
			return true
		}
	}
	return false
}

func cutUTF8(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
