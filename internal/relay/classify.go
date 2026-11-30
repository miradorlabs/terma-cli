package relay

import (
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/shape"
)

type FieldClass string

const (
	FieldSafe         FieldClass = "safe"
	FieldPrompt       FieldClass = "prompt"
	FieldToolContent  FieldClass = "tool_content"
	FieldUnclassified FieldClass = "unclassified"
)

type FieldSite string

const (
	SiteRecord   FieldSite = "record"
	SiteMetric   FieldSite = "metric"
	SiteResource FieldSite = "resource"
	SiteEvent    FieldSite = "event"
)

type FieldQuery struct {
	Site  FieldSite `json:"site"`
	Event string    `json:"event,omitempty"`
	Key   string    `json:"key"`
}

type FieldVerdict struct {
	Class FieldClass `json:"class"`
	Kept  []string   `json:"kept"`
}

const sample = "what was said"

var kinds = []struct {
	name  string
	value *commonpb.AnyValue
}{
	{"text", &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: sample}}},
	{"number", &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 7}}},
	{"bool", &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
	{"list", &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{}}}},
	{"map", &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{}}}},
	{"bytes", &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: []byte(sample)}}},
}

func Classify(capturers []shape.Capturer, queries []FieldQuery) []FieldVerdict {
	ru := compose(nil, capturers)
	out := make([]FieldVerdict, len(queries))
	for i, q := range queries {
		out[i] = FieldVerdict{Class: ru.classify(q), Kept: []string{}}
		for _, k := range kinds {
			if kv, _ := ru.apply(q, k.value, false, false); kv != nil && proto.Equal(kv.GetValue(), k.value) {
				out[i].Kept = append(out[i].Kept, k.name)
			}
		}
	}
	return out
}

func (ru *rules) classify(q FieldQuery) FieldClass {
	text := kinds[0].value
	if _, unclassified := ru.apply(q, text, false, false); unclassified {
		return FieldUnclassified
	}
	if kv, _ := ru.apply(q, text, false, true); kv == nil || !proto.Equal(kv.GetValue(), text) {
		return FieldPrompt
	}
	if kv, _ := ru.apply(q, text, true, false); kv == nil {
		return FieldToolContent
	}
	return FieldSafe
}

func (ru *rules) apply(q FieldQuery, v *commonpb.AnyValue, prompts, toolContent bool) (*commonpb.KeyValue, bool) {
	attrs := []*commonpb.KeyValue{{Key: q.Key, Value: proto.Clone(v).(*commonpb.AnyValue)}}
	var p *part
	var after func() []*commonpb.KeyValue
	switch q.Site {
	case SiteEvent:
		sp := &tracepb.Span{Name: "span", Events: []*tracepb.Span_Event{{Name: q.Event, Attributes: attrs}}}
		p = &part{signal: Traces, msg: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: &resourcepb.Resource{},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{sp}}}}}}}
		after = func() []*commonpb.KeyValue {
			if len(sp.Events) == 0 {
				return nil
			}
			return sp.Events[0].Attributes
		}
	case SiteMetric:
		pt := &metricspb.NumberDataPoint{Attributes: attrs}
		p = &part{signal: Metrics, msg: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: &resourcepb.Resource{},
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: q.Event,
				Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: []*metricspb.NumberDataPoint{pt}}}}}}}}}}}
		after = func() []*commonpb.KeyValue { return pt.Attributes }
	case SiteResource:
		res := &resourcepb.Resource{Attributes: attrs}
		p = &part{signal: Logs, msg: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: res,
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{}}}}}}}}
		after = func() []*commonpb.KeyValue { return res.Attributes }
	default:
		rec := &logspb.LogRecord{Attributes: attrs}
		p = &part{signal: Logs, msg: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: &resourcepb.Resource{},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{rec}}}}}}}
		after = func() []*commonpb.KeyValue { return rec.Attributes }
	}
	counted := map[string]int{}
	ru.withhold(p, prompts, toolContent, counted)
	for _, kv := range after() {
		if kv.GetKey() == q.Key {
			return kv, len(counted) > 0
		}
	}
	return nil, len(counted) > 0
}
