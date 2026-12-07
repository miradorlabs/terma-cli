package relay

import (
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestWithheldContentFiltersMetricMetadata(t *testing.T) {
	t.Parallel()
	for _, flags := range [][2]bool{{false, false}, {false, true}, {true, false}} {
		prompts, toolContent := flags[0], flags[1]
		mt := &metricspb.Metric{Name: "m.gauge", Metadata: []*commonpb.KeyValue{kv("prompt", "PRIVATE"),
			kv("gen_ai.tool.call.arguments", "PRIVATE"), kv("x.note", "PRIVATE"), kv("service.name", "codex")},
			Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{}}}}}
		testRules.withhold(&part{signal: Metrics, msg: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{mt}}}}}}}, prompts, toolContent, map[string]int{})
		if got := attr(mt.Metadata, "prompt"); (got == "PRIVATE") != prompts {
			t.Errorf("prompts=%v toolContent=%v: metadata prompt is %q", prompts, toolContent, got)
		}
		if got := attr(mt.Metadata, "gen_ai.tool.call.arguments"); (got == "PRIVATE") != toolContent {
			t.Errorf("prompts=%v toolContent=%v: metadata tool arguments are %q", prompts, toolContent, got)
		}
		if attr(mt.Metadata, "x.note") != "" || attr(mt.Metadata, "service.name") != "codex" {
			t.Errorf("prompts=%v toolContent=%v: metadata %v", prompts, toolContent, mt.Metadata)
		}
	}
}

func TestWithheldContentHashesCodexPrincipalOnce(t *testing.T) {
	t.Parallel()
	const account = "12345"
	cases := map[string]struct {
		email                *commonpb.AnyValue
		prompts, toolContent bool
		event                bool
	}{
		"tool event":            {email: strValue("dev@example.com"), toolContent: true, event: true},
		"numeric email":         {email: strValue("67890")},
		"numeric email in tool": {email: strValue("67890"), toolContent: true, event: true},
		"integer email":         {email: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 67890}}, prompts: true},
	}
	for name, tc := range cases {
		attrs := []*commonpb.KeyValue{kv("conversation.id", "01a108fc"), kv(semconv.TermaAccountSeatIDKey, "forged"),
			kv("user.account_id", account), {Key: "user.email", Value: tc.email}}
		var p *part
		if tc.event {
			p = &part{signal: Traces, msg: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{Events: []*tracepb.Span_Event{{Name: "tool.output", Attributes: attrs}}}}}}}}}}
		} else {
			p = &part{signal: Logs, msg: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{Attributes: attrs}}}}}}}}
		}
		testRules.withhold(p, tc.prompts, tc.toolContent, map[string]int{})
		if n := testRules.withhold(p, tc.prompts, tc.toolContent, map[string]int{}); n != 0 {
			t.Errorf("%s: second pass changed %d lists", name, n)
		}
		switch m := p.msg.(type) {
		case *tracepb.TracesData:
			attrs = m.ResourceSpans[0].ScopeSpans[0].Spans[0].Events[0].Attributes
		case *logspb.LogsData:
			attrs = m.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Attributes
		}
		var seats []string
		for _, a := range attrs {
			switch a.GetKey() {
			case "user.email":
				t.Errorf("%s: user.email left: %v", name, a.GetValue())
			case semconv.TermaAccountSeatIDKey:
				seats = append(seats, a.GetValue().GetStringValue())
			}
		}
		want := []string{shape.SeatID(account, tc.email.GetStringValue())}
		if tc.email.GetStringValue() == "" {
			want = []string{"forged"}
		}
		if len(seats) != 1 || seats[0] != want[0] || attr(attrs, "user.account_id") != account {
			t.Errorf("%s: seats %q, account %q", name, seats, attr(attrs, "user.account_id"))
		}
	}
}

func TestWithheldContentDropsAnEventEmailWithoutItsMarker(t *testing.T) {
	t.Parallel()
	ev := &tracepb.Span_Event{Name: "tool.output", Attributes: []*commonpb.KeyValue{kv("user.email", "dev@example.com"), kv("output", "kept")}}
	sp := &tracepb.Span{Attributes: []*commonpb.KeyValue{kv("conversation.id", "01a108fc"), kv("user.account_id", "12345"),
		kv("user.email", "dev@example.com")}, Events: []*tracepb.Span_Event{ev}}
	testRules.withhold(&part{signal: Traces, msg: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{sp}}}}}}}, false, true, map[string]int{})
	if attr(ev.Attributes, "user.email") != "" || attr(ev.Attributes, "output") != "kept" {
		t.Errorf("event attributes %v", ev.Attributes)
	}
	if attr(sp.Attributes, "user.email") != "" || attr(sp.Attributes, semconv.TermaAccountSeatIDKey) != shape.SeatID("12345", "dev@example.com") {
		t.Errorf("span attributes %v", sp.Attributes)
	}
}

func TestSplitMetricPartsWithholdTheirOwnMetadata(t *testing.T) {
	t.Parallel()
	m := &metricspb.Metric{Name: "m.gauge", Metadata: []*commonpb.KeyValue{kv("gen_ai.tool.call.arguments", "TOOL"), kv("gen_ai.prompt", "PROMPT"), kv("prompt", "ASKED")},
		Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
			{Attributes: []*commonpb.KeyValue{kv("session.id", "s1")}}, {Attributes: []*commonpb.KeyValue{kv("session.id", "s2")}}}}}}
	pieces := testRules.splitMetric("", m, nil)
	if len(pieces) != 2 {
		t.Fatalf("pieces %v", pieces)
	}
	withhold := func(s string, prompts, toolContent bool) *metricspb.Metric {
		mt := pieces[s].metric
		testRules.withhold(&part{signal: Metrics, msg: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{mt}}}}}}}, prompts, toolContent, map[string]int{})
		return mt
	}
	noPrompt, noTool := withhold("s1", false, true), withhold("s2", true, false)
	if attr(noPrompt.Metadata, "gen_ai.prompt") != "" || attr(noPrompt.Metadata, "prompt") != defaultMarker || attr(noPrompt.Metadata, "gen_ai.tool.call.arguments") != "TOOL" {
		t.Errorf("prompts withheld, metadata %v", noPrompt.Metadata)
	}
	if attr(noTool.Metadata, "gen_ai.tool.call.arguments") != "" || attr(noTool.Metadata, "gen_ai.prompt") != "PROMPT" || attr(noTool.Metadata, "prompt") != "ASKED" {
		t.Errorf("tool content withheld, metadata %v", noTool.Metadata)
	}
}
