package relay

import (
	"fmt"
	"math/rand/v2"
	"slices"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type propCanaries struct {
	prompt, tool, always []string
}

func (c *propCanaries) add(dst *[]string, rng *rand.Rand, tag string) string {
	tok := fmt.Sprintf("CNRY_%s_%016x", tag, rng.Uint64())
	*dst = append(*dst, tok)
	return tok
}

func propAnyValue(rng *rand.Rand, tok string) *commonpb.AnyValue {
	switch rng.IntN(4) {
	case 0:
		return strValue(tok)
	case 1:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: []byte(tok)}}
	case 2:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{
			Values: []*commonpb.AnyValue{strValue(tok)},
		}}}
	default:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
			Values: []*commonpb.KeyValue{{Key: "nested", Value: strValue(tok)}},
		}}}
	}
}

func propPick(rng *rand.Rand, list []string) string { return list[rng.IntN(len(list))] }

func propMessageEnvelope(rng *rand.Rand, c *propCanaries) *commonpb.AnyValue {
	switch rng.IntN(5) {
	case 0:
		pText := c.add(&c.prompt, rng, "P_MSGT")
		pReason := c.add(&c.prompt, rng, "P_MSGR")
		tCall := c.add(&c.tool, rng, "T_CALL")
		tResp := c.add(&c.tool, rng, "T_RESP")
		tExtra := c.add(&c.tool, rng, "T_XTRA")
		tName := c.add(&c.tool, rng, "T_NAME")
		tToolText := c.add(&c.tool, rng, "T_TTXT")
		raw := fmt.Sprintf(
			`[{"role":"user","name":%q,"extra_key":%q,"parts":[{"type":"text","content":%q},{"type":"text","content":%q,"extra":"bad"}]},`+
				`{"role":"assistant","parts":[{"type":"reasoning","content":%q},{"type":"tool_call","id":"c1","name":"bash","arguments":%q}]},`+
				`{"role":"tool","name":"bash","parts":[{"type":"tool_call_response","id":"c1","response":%q},{"type":"text","content":%q}]}]`,
			tName, tExtra, pText, tExtra, pReason, tCall, tResp, tToolText,
		)
		return strValue(raw)
	case 1:
		return strValue("not-json-" + c.add(&c.tool, rng, "T_BADJ"))
	case 2:
		return strValue(fmt.Sprintf(`[{"role":"user","content":%q}]`, c.add(&c.tool, rng, "T_NOP")))
	case 3:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{
			Values: []*commonpb.AnyValue{strValue(c.add(&c.tool, rng, "T_ARR"))},
		}}}
	default:
		tok := c.add(&c.tool, rng, "T_ROLE")
		return strValue(fmt.Sprintf(`[{"role":"ToolResult","name":%q,"parts":[{"type":"text","content":%q}]}]`, tok, tok))
	}
}

func propAttrs(rng *rand.Rand, c *propCanaries, toolEvent bool) []*commonpb.KeyValue {
	attrs := []*commonpb.KeyValue{
		kv("session.id", fmt.Sprintf("sess-%d", rng.IntN(1000))),
		kv("model", "test-model"),
		kv("gen_ai.usage.input_tokens", "42"),
		{Key: propPick(rng, testRules.promptFields), Value: propAnyValue(rng, c.add(&c.prompt, rng, "P_PF"))},
		{Key: propPick(rng, testRules.resourcePromptFields), Value: propAnyValue(rng, c.add(&c.prompt, rng, "P_RPF"))},
		{Key: propPick(rng, testRules.toolContentFields), Value: propAnyValue(rng, c.add(&c.tool, rng, "T_TCF"))},
		{Key: propPick(rng, checkoutContentKeys), Value: propAnyValue(rng, c.add(&c.tool, rng, "T_CCK"))},
		{Key: propPick(rng, testRules.messageFields), Value: propMessageEnvelope(rng, c)},
	}
	if key := propPick(rng, testRules.promptDropFields); !slices.Contains(testRules.messageFields, key) {
		attrs = append(attrs, &commonpb.KeyValue{Key: key, Value: propAnyValue(rng, c.add(&c.prompt, rng, "P_PDF"))})
	}
	unkKey := fmt.Sprintf("custom.unknown.attr.%d", rng.IntN(100))
	if toolEvent {
		attrs = append(attrs, &commonpb.KeyValue{Key: unkKey, Value: propAnyValue(rng, c.add(&c.tool, rng, "T_TEU"))})
	} else {
		attrs = append(attrs, &commonpb.KeyValue{Key: unkKey, Value: propAnyValue(rng, c.add(&c.always, rng, "A_UNK"))})
	}
	if rng.IntN(2) == 0 {
		attrs = append(attrs, propCodexPrincipal(rng, c)...)
	}
	return attrs
}

func propCodexPrincipal(rng *rand.Rand, c *propCanaries) []*commonpb.KeyValue {
	account := propPick(rng, []string{"12345", "00000000-0000-4000-8000-000000000001"})
	var email *commonpb.AnyValue
	switch rng.IntN(3) {
	case 0:
		email = strValue(c.add(&c.always, rng, "A_EMAIL") + "@example.com")
	case 1:
		email = strValue("67890")
	default:
		email = &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 67890}}
	}
	return []*commonpb.KeyValue{kv("conversation.id", fmt.Sprintf("conv-%d", rng.IntN(1000))),
		kv("user.account_id", account), {Key: "user.email", Value: email}}
}

func propResource(rng *rand.Rand, c *propCanaries) *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
		kv("service.name", "agent-test"),
		kv(semconv.VCSRepositoryNameKey, "repo"),
		kv(semconv.TermaUserIDKey, "u1"),
		{Key: propPick(rng, testRules.resourcePromptFields), Value: propAnyValue(rng, c.add(&c.prompt, rng, "P_RESPF"))},
		{Key: propPick(rng, testRules.promptDropFields), Value: propAnyValue(rng, c.add(&c.prompt, rng, "P_RESPDF"))},
		{Key: propPick(rng, checkoutContentKeys), Value: propAnyValue(rng, c.add(&c.tool, rng, "T_RESCCK"))},
		{Key: propPick(rng, testRules.toolContentFields), Value: propAnyValue(rng, c.add(&c.tool, rng, "T_RESTCF"))},
		{Key: fmt.Sprintf("custom.res.%d", rng.IntN(50)), Value: propAnyValue(rng, c.add(&c.always, rng, "A_RESU"))},
	}}
}

func propLogsPayload(rng *rand.Rand, c *propCanaries) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: propResource(rng, c),
		ScopeLogs: []*logspb.ScopeLogs{{
			Scope: &commonpb.InstrumentationScope{Name: "test", Attributes: propAttrs(rng, c, false)},
			LogRecords: []*logspb.LogRecord{
				{
					Attributes: append(propAttrs(rng, c, false), kv("event.name", propPick(rng, testRules.promptBodyEvents))),
					Body:       propAnyValue(rng, c.add(&c.prompt, rng, "P_BODY")),
				},
				{
					Attributes: append(propAttrs(rng, c, false), kv("event.name", "api_request")),
					Body:       propAnyValue(rng, c.add(&c.always, rng, "A_BODY")),
				},
				{
					Attributes: append(propAttrs(rng, c, false), kv("event.name", "api_request")),
					Body:       strValue("api_request"),
				},
			},
		}},
	}}}
}

func propTracesPayload(rng *rand.Rand, c *propCanaries) *tracepb.TracesData {
	sp := &tracepb.Span{
		TraceId:    make([]byte, 16),
		SpanId:     []byte{1, 2, 3, 4, 5, 6, 7, 8},
		Name:       "chat",
		Status:     &tracepb.Status{Message: c.add(&c.always, rng, "A_STAT")},
		Attributes: propAttrs(rng, c, false),
		Links:      []*tracepb.Span_Link{{Attributes: propAttrs(rng, c, false)}},
		Events: []*tracepb.Span_Event{
			{Name: propPick(rng, testRules.toolContentEvents), Attributes: propAttrs(rng, c, true)},
			{Name: "non_tool_event", Attributes: propAttrs(rng, c, false)},
		},
	}
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: propResource(rng, c),
		ScopeSpans: []*tracepb.ScopeSpans{{
			Scope: &commonpb.InstrumentationScope{Name: "test", Attributes: propAttrs(rng, c, false)},
			Spans: []*tracepb.Span{sp},
		}},
	}}}
}

func propMetricsPayload(rng *rand.Rand, c *propCanaries) *metricspb.MetricsData {
	ex := func() []*metricspb.Exemplar {
		return []*metricspb.Exemplar{{FilteredAttributes: propAttrs(rng, c, false)}}
	}
	meta := func() []*commonpb.KeyValue { return propAttrs(rng, c, false) }
	return &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: propResource(rng, c),
		ScopeMetrics: []*metricspb.ScopeMetrics{{
			Scope: &commonpb.InstrumentationScope{Name: "test", Attributes: propAttrs(rng, c, false)},
			Metrics: []*metricspb.Metric{
				{Name: "m.sum", Metadata: meta(), Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
					DataPoints: []*metricspb.NumberDataPoint{{Attributes: propAttrs(rng, c, false), Exemplars: ex()}},
				}}},
				{Name: "m.gauge", Metadata: meta(), Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
					DataPoints: []*metricspb.NumberDataPoint{{Attributes: propAttrs(rng, c, false), Exemplars: ex()}},
				}}},
				{Name: "m.hist", Metadata: meta(), Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
					DataPoints: []*metricspb.HistogramDataPoint{{Attributes: propAttrs(rng, c, false), Exemplars: ex()}},
				}}},
				{Name: "m.exphist", Metadata: meta(), Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{
					DataPoints: []*metricspb.ExponentialHistogramDataPoint{{Attributes: propAttrs(rng, c, false), Exemplars: ex()}},
				}}},
				{Name: "m.summary", Metadata: meta(), Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{
					DataPoints: []*metricspb.SummaryDataPoint{{Attributes: propAttrs(rng, c, false)}},
				}}},
			},
		}},
	}}}
}
