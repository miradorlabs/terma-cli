package relay

import (
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func guardianProbe(thread string) *logspb.LogRecord {
	return &logspb.LogRecord{Body: strValue("Guardian probe comparison"), Attributes: []*commonpb.KeyValue{
		kv("event.name", "codex.guardian_probe_comparison"), kv("stage", "tool"), kv("thread_id", thread),
		kv("turn_id", "01a23700-1102-7b53-a755-a52d68fbd95e"), kv("call_id", "call_telemetry"), kv("model", "gpt-6.2-sol"),
		kv("guardian_context_mode", "thread_owned"), kv("scope", "tool_item"), kv("probe_review", "not_reported"),
	}}
}

func TestCodexGuardianProbeComparisonFollowsItsThread(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	f.claims["G"] = claim.Claim{ProjectID: "p1", Tool: "codex"}
	r, srv := f.relay(t, u, allPolicies(u))
	body, _ := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "codex_exec"), kv("service.version", "0.173.0")}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{
			guardianProbe("B"), guardianProbe("G"), guardianProbe("unclaimed"),
		}}},
	}}})
	post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false)
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 2 })
	got, projects := u.logs(t)
	if len(got["Bearer key-p1"]) != 1 || len(got["Bearer key-p2"]) != 1 || projects["Bearer key-p1"] != "p1" || projects["Bearer key-p2"] != "p2" {
		t.Fatalf("forwarded %v to %v", got, projects)
	}
	if attr(got["Bearer key-p1"][0].Attributes, "thread_id") != "G" || attr(got["Bearer key-p2"][0].Attributes, "thread_id") != "B" {
		t.Fatalf("a guardian record went to another thread's project: %v", got)
	}
	withheld := got["Bearer key-p2"][0].Attributes
	if attr(withheld, "guardian_context_mode") != "thread_owned" || attr(withheld, "probe_review") != "not_reported" ||
		attr(withheld, "stage") != "tool" || attr(withheld, "scope") != "" {
		t.Fatalf("withheld guardian record %v", withheld)
	}
	if attr(got["Bearer key-p1"][0].Attributes, "scope") != "tool_item" {
		t.Fatalf("a policy with prompts lost scope: %v", got["Bearer key-p1"][0].Attributes)
	}
	f.mu.Lock()
	f.now = f.now.Add(2 * time.Minute)
	f.mu.Unlock()
	r.sweep()
	c := r.Stats().Snapshot().Counters
	if c["dropped.unclaimed_expired.logs"] != 1 || c["forwarded.logs"] != 2 || c["attributed_by_process.logs"] != 0 {
		t.Fatalf("stats = %v", c)
	}
	for k := range c {
		if strings.HasPrefix(k, "unclassified.") {
			t.Errorf("guardian record met unclassified %s", k)
		}
	}
}

func TestCodex0173FieldsAreClassified(t *testing.T) {
	t.Parallel()
	q := func(metric, key string) FieldQuery { return FieldQuery{Site: SiteMetric, Event: metric, Key: key} }
	for _, c := range []struct {
		q     FieldQuery
		class FieldClass
	}{
		{FieldQuery{Site: SiteRecord, Key: "config.legacy_multi_agent_disabled_sources"}, FieldSafe},
		{FieldQuery{Site: SiteRecord, Key: "guardian_context_mode"}, FieldSafe},
		{FieldQuery{Site: SiteRecord, Key: "probe_review"}, FieldSafe},
		{FieldQuery{Site: SiteRecord, Key: "scope"}, FieldPrompt},
		{FieldQuery{Site: SiteEvent, Event: "codex.turn_profile", Key: "critical_path_status"}, FieldSafe},
		{q("codex.responses.reasoning_replay", "report"), FieldSafe},
		{q("codex.exec_command.calls", "shell_snapshot_mode"), FieldSafe},
		{q("codex.exec_command.duration_total_ms", "shell_snapshot_mode"), FieldSafe},
		{q("codex.some_other_metric", "report"), FieldUnclassified},
		{q("codex.some_other_metric", "shell_snapshot_mode"), FieldUnclassified},
	} {
		if got := Classify(testCapturers, []FieldQuery{c.q}); got[0].Class != c.class {
			t.Errorf("Classify(%+v) = %s, want %s", c.q, got[0].Class, c.class)
		}
	}
}

func TestWithheldContentKeepsCodex0173Fields(t *testing.T) {
	t.Parallel()
	start := &logspb.LogRecord{Attributes: []*commonpb.KeyValue{kv("event.name", "codex.conversation_starts"),
		kv("conversation.id", "B"), kv("config.legacy_multi_agent_disabled_sources", "user,project")}}
	turn := &tracepb.Span_Event{Name: "codex.turn_profile", Attributes: []*commonpb.KeyValue{kv("event.name", "codex.turn_profile"),
		kv("conversation.id", "B"), kv("critical_path_status", "disabled")}}
	point := func(name string, attrs ...*commonpb.KeyValue) *metricspb.Metric {
		return &metricspb.Metric{Name: name, Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: []*metricspb.NumberDataPoint{{Attributes: attrs}}}}}
	}
	metrics := []*metricspb.Metric{
		point("codex.responses.reasoning_replay", kv("model", "gpt-6.2-sol"), kv("report", "unavailable")),
		point("codex.exec_command.calls", kv("shell_snapshot_mode", "v1"), kv("success", "true")),
		point("codex.exec_command.duration_total_ms", kv("shell_snapshot_mode", "v1"), kv("success", "true")),
	}
	unclassified := map[string]int{}
	testRules.withhold(&part{signal: Logs, msg: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{start}}}}}}}, false, false, unclassified)
	testRules.withhold(&part{signal: Traces, msg: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{Name: "turn", Events: []*tracepb.Span_Event{turn}}}}}}}}}, false, false, unclassified)
	testRules.withhold(&part{signal: Metrics, msg: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: metrics}}}}}}, false, false, unclassified)
	if len(unclassified) != 0 {
		t.Fatalf("unclassified %v", unclassified)
	}
	pt := func(i int) []*commonpb.KeyValue { return metrics[i].GetSum().GetDataPoints()[0].GetAttributes() }
	if attr(start.Attributes, "config.legacy_multi_agent_disabled_sources") != "user,project" ||
		attr(turn.Attributes, "critical_path_status") != "disabled" || attr(pt(0), "report") != "unavailable" ||
		attr(pt(1), "shell_snapshot_mode") != "v1" || attr(pt(2), "shell_snapshot_mode") != "v1" {
		t.Fatalf("withheld %v %v %v %v %v", start.Attributes, turn.Attributes, pt(0), pt(1), pt(2))
	}
}
