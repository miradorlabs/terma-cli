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

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	truncatedSuffix  = "…[truncated]"
	truncateLeafKeep = 32
)

var truncateExemptKeys = map[string]bool{
	semconv.SessionIDKey:              true,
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

func fitLogRecord(rl *logspb.ResourceLogs, sl *logspb.ScopeLogs, lr *logspb.LogRecord, maxBytes int, result *agents.HistoryResult) (*logspb.LogRecord, bool) {
	c := proto.CloneOf(lr)
	c.Attributes = stampTruncated(c.Attributes)
	env := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  rl.GetResource(),
		SchemaUrl: rl.GetSchemaUrl(),
		ScopeLogs: []*logspb.ScopeLogs{{Scope: sl.GetScope(), SchemaUrl: sl.GetSchemaUrl(), LogRecords: []*logspb.LogRecord{c}}},
	}}}
	if result != nil && matchesResult(sl, c, result) {
		if v, ok := uniqueValue(c.Attributes, result.WireKey).GetValue().(*commonpb.AnyValue_StringValue); ok {
			original := v.StringValue
			leaf := truncLeaf{get: func() string { return v.StringValue }, set: func(s string) { v.StringValue = s }}
			if shrinkLeaves(env, []truncLeaf{leaf}, maxBytes) {
				return c, true
			}
			v.StringValue = original
		}
	}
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

func exemptFromTruncation(key string) bool {
	return truncateExemptKeys[key] || key == "id" || strings.HasSuffix(key, ".id") || strings.HasSuffix(key, "_id")
}

func collectAttrLeaves(leaves []truncLeaf, prefix string, attrs []*commonpb.KeyValue) []truncLeaf {
	for _, kv := range attrs {
		if kv.GetValue() == nil || exemptFromTruncation(kv.GetKey()) {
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
			if kv.GetValue() != nil && !exemptFromTruncation(kv.GetKey()) {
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
	original := make([]string, len(order))
	for i, idx := range order {
		original[i] = leaves[idx].get()
	}
	applied := 0
	fits := func(n int) bool {
		for applied < n {
			cur := original[applied]
			if len(cur) > truncateLeafKeep+len(truncatedSuffix) {
				leaves[order[applied]].set(cutUTF8(cur, truncateLeafKeep) + truncatedSuffix)
			}
			applied++
		}
		for applied > n {
			applied--
			leaves[order[applied]].set(original[applied])
		}
		return proto.Size(env) <= maxBytes
	}
	if !fits(len(order)) {
		return false
	}
	lo, hi := 0, len(order)
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if fits(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	fits(lo)
	cur := original[lo]
	keep := max(truncateLeafKeep, len(cur)-(proto.Size(env)-maxBytes)-len(truncatedSuffix))
	leaves[order[lo]].set(cutUTF8(cur, keep) + truncatedSuffix)
	return proto.Size(env) <= maxBytes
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
