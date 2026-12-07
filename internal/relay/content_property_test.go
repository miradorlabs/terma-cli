package relay

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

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

func assertNoLeakedCanaries(t *testing.T, wire []byte, c *propCanaries, prompts, toolContent bool) {
	t.Helper()
	check := func(kind string, toks []string) {
		for _, tok := range toks {
			if bytes.Contains(wire, []byte(tok)) {
				t.Fatalf("%s canary %q survived prompts=%v toolContent=%v", kind, tok, prompts, toolContent)
			}
		}
	}
	if !prompts {
		check("prompt", c.prompt)
	}
	if !toolContent {
		check("tool", c.tool)
	}
	if !prompts || !toolContent {
		check("always-withheld", c.always)
		if bytes.Contains(wire, []byte("user.email")) {
			t.Fatalf("user.email survived prompts=%v toolContent=%v", prompts, toolContent)
		}
	}
}

func TestWithholdNoCanaryLeakAndIdempotenceProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x52454c4159, 0x1020304050607080))
	filter := NewContentFilter(testCapturers)
	policies := [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}}
	for iter := range 120 {
		prompts, toolContent := policies[iter%4][0], policies[iter%4][1]
		for _, sig := range []Signal{Logs, Traces, Metrics} {
			c := &propCanaries{}
			var msg proto.Message
			switch sig {
			case Logs:
				msg = propLogsPayload(rng, c)
			case Traces:
				msg = propTracesPayload(rng, c)
			case Metrics:
				msg = propMetricsPayload(rng, c)
			}
			switch {
			case sig == Logs && iter%2 == 0:
				filter.FilterLogs(msg.(*logspb.LogsData), prompts, toolContent)
			case sig == Traces && iter%2 == 0:
				filter.FilterTraces(msg.(*tracepb.TracesData), prompts, toolContent)
			default:
				testRules.withhold(&part{signal: sig, msg: msg}, prompts, toolContent, map[string]int{})
			}
			wire1, err := proto.Marshal(msg)
			if err != nil {
				t.Fatalf("marshal pass 1: %v", err)
			}
			assertNoLeakedCanaries(t, wire1, c, prompts, toolContent)
			snap := proto.Clone(msg)
			unclassified2 := map[string]int{}
			changed2 := testRules.withhold(&part{signal: sig, msg: msg}, prompts, toolContent, unclassified2)
			if changed2 != 0 || len(unclassified2) != 0 || !proto.Equal(snap, msg) {
				t.Fatalf("iter %d sig %s (%v,%v): second withhold changed=%d unclassified=%v", iter, sig, prompts, toolContent, changed2, unclassified2)
			}
		}
	}
}

func TestWithholdNoPanicOnMalformedAndNilProperty(t *testing.T) {
	t.Parallel()
	var nilFilter *ContentFilter
	nilFilter.FilterLogs(nil, false, false)
	nilFilter.FilterTraces(nil, false, false)
	filter := NewContentFilter(testCapturers)
	filter.FilterLogs(nil, false, false)
	filter.FilterTraces(nil, false, false)

	samples := []part{
		{signal: Logs, msg: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
				Attributes: []*commonpb.KeyValue{{Key: "prompt"}, {Key: "gen_ai.input.messages"}, {Key: "unknown.k"}},
			}}}},
		}}}},
		{signal: Traces, msg: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				Attributes: []*commonpb.KeyValue{{Key: "prompt"}, {Key: "gen_ai.output.messages"}},
				Links:      []*tracepb.Span_Link{{}},
				Events:     []*tracepb.Span_Event{{Name: "tool.output"}, {Name: "other"}},
			}}}},
		}}}},
		{signal: Metrics, msg: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: "empty"}}}},
		}}}},
	}
	for _, pol := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
		for _, s := range samples {
			testRules.withhold(&part{signal: s.signal, msg: proto.Clone(s.msg)}, pol[0], pol[1], map[string]int{})
		}
	}
	rng := rand.New(rand.NewPCG(0xdeadbeef, 0xcafebabe))
	for range 200 {
		raw := make([]byte, rng.IntN(256))
		for i := range raw {
			raw[i] = byte(rng.UintN(256))
		}
		_, _, _ = ParsePartialSuccess(raw)
		for _, target := range []struct {
			sig Signal
			msg proto.Message
		}{{Logs, &logspb.LogsData{}}, {Traces, &tracepb.TracesData{}}, {Metrics, &metricspb.MetricsData{}}} {
			if proto.Unmarshal(raw, target.msg) == nil {
				testRules.withhold(&part{signal: target.sig, msg: target.msg}, false, false, map[string]int{})
			}
		}
	}
}

func FuzzWithholdOTLP(f *testing.F) {
	seedLog, _ := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "a"), kv("process.command_line", "secret")}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			Body:       strValue("secret"),
			Attributes: []*commonpb.KeyValue{kv("session.id", "s1"), kv("prompt", "hi"), kv("x.extra", "val")},
		}}}},
	}}})
	seedTrace, _ := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv(semconv.TermaRepositoryRootKey, "/work")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			Status:     &tracepb.Status{Message: "err"},
			Attributes: []*commonpb.KeyValue{kv("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"hi"},{"type":"tool_call","arguments":"x"}]}]`)},
			Events:     []*tracepb.Span_Event{{Name: "tool.output", Attributes: []*commonpb.KeyValue{kv("output", "secret")}}},
		}}}},
	}}})
	seedMetric, _ := proto.Marshal(&metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "m")}},
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
			Name: "m.sum",
			Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: []*metricspb.NumberDataPoint{{
				Attributes: []*commonpb.KeyValue{kv("prompt", "secret"), kv("x.extra", "val")},
			}}}},
		}}}},
	}}})
	principal := []*commonpb.KeyValue{kv("conversation.id", "c1"), kv("user.account_id", "12345"), kv("user.email", "67890")}
	seedPrincipalTrace, _ := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			Events: []*tracepb.Span_Event{{Name: "tool.output", Attributes: append(slices.Clone(principal), kv("output", "secret"))}},
		}}}},
	}}})
	seedPrincipalLog, _ := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: slices.Clone(principal)}}}},
	}}})
	seedMetadata, _ := proto.Marshal(&metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
			Name:     "m.gauge",
			Metadata: []*commonpb.KeyValue{kv("prompt", "secret"), kv("x.extra", "val")},
			Data:     &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{}}}},
		}}}},
	}}})
	f.Add([]byte{}, uint8(0), uint8(0))
	f.Add(seedPrincipalTrace, uint8(1), uint8(2))
	f.Add(seedPrincipalLog, uint8(0), uint8(0))
	f.Add(seedMetadata, uint8(2), uint8(0))
	f.Add(seedLog, uint8(0), uint8(0))
	f.Add(seedTrace, uint8(1), uint8(1))
	f.Add(seedMetric, uint8(2), uint8(2))
	f.Add([]byte(`[{"role":"user","parts":[{"type":"tool_call","arguments":"CNRY_FUZZ_SECRET"}]}]`), uint8(1), uint8(1))
	f.Fuzz(func(t *testing.T, raw []byte, sigSel, mode uint8) {
		prompts, toolContent := mode&1 != 0, mode&2 != 0
		_, _, _ = ParsePartialSuccess(raw)
		var sig Signal
		var msg proto.Message
		switch sigSel % 3 {
		case 0:
			sig, msg = Logs, &logspb.LogsData{}
		case 1:
			sig, msg = Traces, &tracepb.TracesData{}
		default:
			sig, msg = Metrics, &metricspb.MetricsData{}
		}
		if proto.Unmarshal(raw, msg) == nil {
			testRules.withhold(&part{signal: sig, msg: msg}, prompts, toolContent, map[string]int{})
			snap := proto.Clone(msg)
			if changed := testRules.withhold(&part{signal: sig, msg: msg}, prompts, toolContent, map[string]int{}); changed != 0 || !proto.Equal(snap, msg) {
				t.Fatalf("%s withhold not idempotent: changed=%d", sig, changed)
			}
		}
		if len(raw) == 0 || (prompts && toolContent) {
			return
		}
		canary := "FUZZ_CANARY_" + string(raw)
		promptCanary, toolCanary := "FUZZ_PROMPT_"+hex.EncodeToString(raw), "FUZZ_TOOL_"+hex.EncodeToString(raw)
		mm := &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
				Name:     "m.gauge",
				Metadata: []*commonpb.KeyValue{kv("x.unknown", canary), kv("prompt", promptCanary), kv("gen_ai.tool.call.arguments", toolCanary)},
				Data:     &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{}}}},
			}}}},
		}}}
		testRules.withhold(&part{signal: Metrics, msg: mm}, prompts, toolContent, map[string]int{})
		if wire, err := proto.Marshal(mm); err != nil || bytes.Contains(wire, []byte(canary)) ||
			!prompts && bytes.Contains(wire, []byte(promptCanary)) || !toolContent && bytes.Contains(wire, []byte(toolCanary)) {
			t.Fatalf("canary leaked in fuzzed metric metadata (err=%v)", err)
		}
		account := hex.EncodeToString(raw)
		pm := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				Attributes: []*commonpb.KeyValue{kv("conversation.id", "c1"), kv("user.account_id", account), kv("user.email", canary)},
				Events: []*tracepb.Span_Event{{Name: "tool.output", Attributes: []*commonpb.KeyValue{
					kv("conversation.id", "c1"), kv("user.account_id", account), kv("user.email", canary)}}},
			}}}},
		}}}
		testRules.withhold(&part{signal: Traces, msg: pm}, prompts, toolContent, map[string]int{})
		if wire, err := proto.Marshal(pm); err != nil || bytes.Contains(wire, []byte(canary)) || bytes.Contains(wire, []byte("user.email")) {
			t.Fatalf("codex principal email leaked in fuzzed traces (err=%v)", err)
		}
		if !prompts {
			lm := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("process.command_line", canary)}},
				ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
					Body:       strValue(canary),
					Attributes: []*commonpb.KeyValue{kv("prompt", canary), kv("gen_ai.prompt", canary), kv("x.unknown", canary)},
				}}}},
			}}}
			testRules.withhold(&part{signal: Logs, msg: lm}, prompts, toolContent, map[string]int{})
			if wire, err := proto.Marshal(lm); err != nil || bytes.Contains(wire, []byte(canary)) {
				t.Fatalf("prompt canary leaked in fuzzed logs (err=%v)", err)
			}
		}
		if !toolContent {
			tm := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv(semconv.TermaRepositoryRootKey, canary)}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
					Status:     &tracepb.Status{Message: canary},
					Attributes: []*commonpb.KeyValue{kv("gen_ai.tool.call.arguments", canary), kv("gen_ai.input.messages", string(raw))},
					Events:     []*tracepb.Span_Event{{Name: "tool.output", Attributes: []*commonpb.KeyValue{kv("output", canary)}}},
				}}}},
			}}}
			testRules.withhold(&part{signal: Traces, msg: tm}, prompts, toolContent, map[string]int{})
			if wire, err := proto.Marshal(tm); err != nil || bytes.Contains(wire, []byte(canary)) {
				t.Fatalf("tool canary leaked in fuzzed traces (err=%v)", err)
			}
		}
	})
}

func FuzzWithoutToolParts(f *testing.F) {
	f.Add(`[{"role":"user","parts":[{"type":"text","content":"hi"}]}]`)
	f.Add(`[{"role":"assistant","parts":[{"type":"tool_call","arguments":"secret"},{"type":"reasoning","content":"ok"}]}]`)
	f.Add(`[{"role":"tool","name":"bash","parts":[{"type":"text","content":"secret"}]}]`)
	f.Add(`not json`)
	f.Add(`null`)
	f.Fuzz(func(t *testing.T, raw string) {
		said, _, ok := withoutToolParts(strValue(raw))
		if !ok {
			return
		}
		again, did2, ok2 := withoutToolParts(strValue(said))
		if !ok2 || did2 || again != said {
			t.Fatalf("withoutToolParts not idempotent: first=%q second=(%q,%v,%v)", said, again, did2, ok2)
		}
		if said == "null" {
			return
		}
		var msgs []message
		if err := json.Unmarshal([]byte(said), &msgs); err != nil {
			t.Fatalf("output not valid message array: %v (%q)", err, said)
		}
		for _, m := range msgs {
			if m.Role == "" {
				t.Fatalf("surviving message has empty role: %q", said)
			}
			if !strings.EqualFold(m.Role, roleTool) && m.Name != "" {
				t.Fatalf("non-tool message retained name %q: %q", m.Name, said)
			}
			isSaid := slices.ContainsFunc(saidRoles, func(r string) bool { return strings.EqualFold(m.Role, r) })
			if !isSaid && len(m.Parts) > 0 {
				t.Fatalf("non-said role %q retained parts: %q", m.Role, said)
			}
			for _, rawPart := range m.Parts {
				var obj map[string]json.RawMessage
				if err := json.Unmarshal(rawPart, &obj); err != nil || len(obj) != 2 || obj["type"] == nil || obj["content"] == nil {
					t.Fatalf("surviving part has unexpected shape: %s", rawPart)
				}
				var sp saidPart
				if err := json.Unmarshal(rawPart, &sp); err != nil || !slices.Contains(saidParts, sp.Type) {
					t.Fatalf("surviving part has forbidden type: %s", rawPart)
				}
			}
		}
	})
}
