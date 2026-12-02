package pi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	scopeVersion   = "2"
	maxText        = 64 * 1024
	maxToolContent = 16 * 1024
	maxError       = 1024
	maxMCPName     = 256
	maxValidMs     = 9.2e12
	maxDurationMs  = 365 * 24 * 3600 * 1000
	spanKindClient = tracepb.Span_SPAN_KIND_CLIENT
	spanKindInner  = tracepb.Span_SPAN_KIND_INTERNAL
)

func piTraceID(session string) []byte {
	sum := sha256.Sum256([]byte(name + ":" + session))
	return sum[:16]
}

func piCallSpanID(session, callID string) []byte {
	sum := sha256.Sum256([]byte("terma-pi-span:call:" + session + ":" + callID))
	return sum[:8]
}

func piToolSpanID(qualified string) []byte {
	sum := sha256.Sum256([]byte("terma-pi-span:tool:" + qualified))
	return sum[:8]
}

func qualifyToolCallID(session, callID, toolCallID string) string {
	return session + ":" + callID + ":" + toolCallID
}

func msNanos(ms float64) uint64 {
	r := math.Round(ms)
	if !(r >= 0 && r <= maxValidMs) {
		return 0
	}
	return uint64(r) * 1_000_000
}

func validMs(ms float64) bool { return ms >= 0 && ms <= maxValidMs }

func validDuration(d *float64) (float64, bool) {
	if d == nil || !(*d >= 0 && *d <= maxDurationMs) {
		return 0, false
	}
	return *d, true
}

func parseMs(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return 0, false
		}
		ms := float64(t.UnixMilli())
		return ms, validMs(ms)
	}
	var n float64
	if json.Unmarshal(raw, &n) != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, validMs(n)
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func cutUTF16(s string, maxUnits int) string {
	if len(s) <= maxUnits {
		return s
	}
	units := 0
	for i, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if units+w > maxUnits {
			return strings.Clone(s[:i])
		}
		units += w
	}
	return s
}

type kvs []*commonpb.KeyValue

func (a *kvs) add(k string, v *commonpb.AnyValue) {
	*a = append(*a, &commonpb.KeyValue{Key: k, Value: v})
}

func (a *kvs) str(k, v string) {
	if v != "" {
		a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}})
	}
}

func (a *kvs) integer(k string, v int64) {
	a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}})
}

func (a *kvs) double(k string, v float64) {
	a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v}})
}

func (a *kvs) num(k string, v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	if v == math.Trunc(v) && math.Abs(v) < 1<<63 {
		a.integer(k, int64(v))
		return
	}
	a.double(k, v)
}

func (a *kvs) boolean(k string, v bool) {
	a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v}})
}

func (a *kvs) strs(k string, v []string) {
	var values []*commonpb.AnyValue
	for _, s := range v {
		values = append(values, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}})
	}
	if len(values) > 0 {
		a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}})
	}
}

type piCost struct {
	Total             *float64 `json:"total"`
	TotalFromProvider *bool    `json:"totalFromProvider"`
}

type piUsage struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cacheRead"`
	CacheWrite *float64 `json:"cacheWrite"`
	Reasoning  *float64 `json:"reasoning"`
	Cost       *piCost  `json:"cost"`
}

func nonNegative(v *float64) (float64, bool) {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 {
		return 0, false
	}
	return *v, true
}

func (a *kvs) usage(u *piUsage, failed bool) {
	if u == nil {
		return
	}
	count := func(k string, v *float64) {
		if n, ok := nonNegative(v); ok && !(failed && n == 0) {
			a.num(k, n)
		}
	}
	count(semconv.GenAIUsageInputTokensKey, u.Input)
	count(semconv.GenAIUsageOutputTokensKey, u.Output)
	count(semconv.GenAIUsageCacheReadInputTokensKey, u.CacheRead)
	count("gen_ai.usage.cache_creation.input_tokens", u.CacheWrite)
	count(semconv.GenAIUsageReasoningOutputTokensKey, u.Reasoning)
	if u.Cost == nil {
		return
	}
	fromProvider := u.Cost.TotalFromProvider
	if total, ok := nonNegative(u.Cost.Total); ok && (!failed || total > 0 || (fromProvider != nil && *fromProvider)) {
		a.double("gen_ai.usage.total_cost", total)
	}
	if fromProvider != nil {
		a.boolean("pi.cost.from_provider", *fromProvider)
	}
}

func textOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string           `json:"type"`
		Text *json.RawMessage `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	first := true
	for _, p := range parts {
		if p.Type != "text" || p.Text == nil {
			continue
		}
		var t string
		if json.Unmarshal(*p.Text, &t) != nil {
			continue
		}
		if !first {
			b.WriteByte('\n')
		}
		first = false
		b.WriteString(t)
	}
	return b.String()
}

func compactArgs(raw json.RawMessage) string {
	var b bytes.Buffer
	if len(raw) == 0 || json.Compact(&b, raw) != nil {
		return ""
	}
	return cutUTF16(b.String(), maxToolContent)
}

func exitCodeOf(text string) (int64, bool) {
	text = strings.TrimRight(text, " \t\r\n\v\f")
	const marker = "Command exited with code "
	i := strings.LastIndex(text, marker)
	if i < 0 || (i > 0 && text[i-1] != '\n') {
		return 0, false
	}
	digits := text[i+len(marker):]
	if digits == "" || strings.TrimLeft(digits, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	return n, err == nil
}

func structuredExitCode(raw json.RawMessage) (float64, bool) {
	var sc struct {
		ExitCode *float64 `json:"exit_code"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &sc) != nil || sc.ExitCode == nil {
		return 0, false
	}
	v := *sc.ExitCode
	if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) >= 1<<63 {
		return 0, false
	}
	return v, true
}

func resourceAttrs(service string, extra ...*commonpb.KeyValue) *resourcepb.Resource {
	var a kvs
	a.str(semconv.ServiceNameKey, service)
	if service == name {
		a.str("telemetry.sdk.name", scope)
	} else {
		a.str(semconv.TermaSchemaVersionKey, semconv.SchemaVersion)
	}
	a.boolean(semconv.TermaSessionHistoricalKey, true)
	return &resourcepb.Resource{Attributes: append(a, extra...)}
}

func tracesOf(spans []*tracepb.Span) *tracepb.TracesData {
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   resourceAttrs(name),
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: scope, Version: scopeVersion}, Spans: spans}},
	}}}
}

func logsOf(service, scopeName, version string, records []*logspb.LogRecord) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  resourceAttrs(service),
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: scopeName, Version: version}, LogRecords: records}},
	}}}
}
