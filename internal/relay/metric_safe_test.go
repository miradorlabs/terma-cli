package relay

import (
	"maps"
	"slices"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

var pinnedMetricSafeKeys = map[string][]string{
	"codex.shell_snapshot.command":                          {"state"},
	"codex.shell_snapshot.wait_ms":                          {"state"},
	"codex.sandbox_integrity.check":                         {"backend", "checker", "dependency"},
	"codex.sandbox_integrity.duration_ms":                   {"backend"},
	"codex.sandbox_integrity.preparation_ms":                {"backend"},
	"codex.tools.registered":                                {"exposure", "tool_mode"},
	"codex.tool.call":                                       {"shell_snapshot_mode"},
	"codex.tool.call.duration_ms":                           {"shell_snapshot_mode"},
	"codex.exec_command.calls":                              {"shell_snapshot_mode"},
	"codex.exec_command.duration_total_ms":                  {"shell_snapshot_mode"},
	"codex.responses.reasoning_replay":                      {"report"},
	"codex.shell_snapshot.v2.wait_ms":                       {"state"},
	"codex.tools.v2.registered":                             {"exposure", "tool_mode"},
	"codex.tool.call.v2.duration_ms":                        {"shell_snapshot_mode"},
	"codex.exec_command.initial_output_collection_calls":    {"shell_snapshot_mode"},
	"codex.exec_command.initial_output_collection_total_ms": {"shell_snapshot_mode"},
	"codex.skills.catalog.entries":                          {"discovery_version"},
	"codex.skills.catalog.v2.entries":                       {"discovery_version"},
	"codex.remote_models.lookup.outcome":                    {"purpose"},
	"codex.cli.config_override.key":                         {"sole_daemon_exclusion"},
	"codex.cli.config_override.launch":                      {"sole_daemon_exclusion"},
	"codex.auth.selection":                                  {"operation"},
	"codex.auth.selection.duration":                         {"operation"},
	"codex.auth.selection.v2.duration":                      {"operation"},
	"codex.auth_storage.operation":                          {"operation"},
	"codex.auth_storage.duration":                           {"operation"},
	"codex.auth_storage.v2.duration":                        {"operation"},
	"codex.statsig.snapshot.configs":                        {"failure_category", "operation"},
	"codex.statsig.snapshot.gates":                          {"failure_category", "operation"},
	"codex.statsig.snapshot.v2.configs":                     {"failure_category", "operation"},
	"codex.statsig.snapshot.v2.gates":                       {"failure_category", "operation"},
	"codex.statsig.update.count":                            {"failure_category", "operation"},
	"codex.statsig.update.duration":                         {"failure_category", "operation"},
	"codex.statsig.update.v2.duration":                      {"failure_category", "operation"},
}

func TestComposedMetricSafeKeysArePinned(t *testing.T) {
	t.Parallel()
	if !maps.EqualFunc(testRules.metricSafeKeys, pinnedMetricSafeKeys, slices.Equal) {
		t.Errorf("the composed metric safe keys are %v, pinned %v", testRules.metricSafeKeys, pinnedMetricSafeKeys)
	}
	for metric, keys := range testRules.metricSafeKeys {
		for _, k := range keys {
			if testRules.safeKey(k) {
				t.Errorf("%s is safe everywhere, so listing it under %s says nothing", k, metric)
			}
		}
	}
}

func TestAKeyIsSafeOnItsMetricAlone(t *testing.T) {
	t.Parallel()
	point := func(metric string) (*part, *metricspb.NumberDataPoint, *metricspb.Exemplar) {
		ex := &metricspb.Exemplar{FilteredAttributes: []*commonpb.KeyValue{kv("state", "prewarm_ready")}}
		pt := &metricspb.NumberDataPoint{Attributes: []*commonpb.KeyValue{kv("state", "prewarm_ready"), kv("outcome", "success")}, Exemplars: []*metricspb.Exemplar{ex}}
		return &part{signal: Metrics, msg: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: &resourcepb.Resource{},
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: metric,
				Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: []*metricspb.NumberDataPoint{pt}}}}}}}}}}}, pt, ex
	}
	for metric, kept := range map[string]bool{"codex.shell_snapshot.command": true, "codex.shell_snapshot.wait_ms": true, "codex.other": false} {
		p, pt, ex := point(metric)
		unclassified := map[string]int{}
		testRules.withhold(p, false, false, unclassified)
		if got := attr(pt.Attributes, "state") != ""; got != kept {
			t.Errorf("%s: state kept %v, want %v", metric, got, kept)
		}
		if got := attr(ex.FilteredAttributes, "state") != ""; got != kept {
			t.Errorf("%s: its exemplar's state kept %v, want %v", metric, got, kept)
		}
		if (unclassified["state"] > 0) == kept {
			t.Errorf("%s: unclassified %v", metric, unclassified)
		}
	}
	if v := Classify(testCapturers, []FieldQuery{
		{Site: SiteMetric, Event: "codex.shell_snapshot.command", Key: "state"},
		{Site: SiteMetric, Event: "codex.other", Key: "state"},
		{Site: SiteRecord, Key: "state"},
	}); v[0].Class != FieldSafe || v[1].Class != FieldUnclassified || v[2].Class != FieldUnclassified {
		t.Errorf("classified %+v: safe on its metric alone", v)
	}
}

func TestEveryPointKindTakesItsMetricsSafeKeys(t *testing.T) {
	t.Parallel()
	attrs := func() []*commonpb.KeyValue { return []*commonpb.KeyValue{kv("state", "prewarm_ready")} }
	sum := &metricspb.NumberDataPoint{Attributes: attrs()}
	gauge := &metricspb.NumberDataPoint{Attributes: attrs()}
	hist := &metricspb.HistogramDataPoint{Attributes: attrs()}
	exp := &metricspb.ExponentialHistogramDataPoint{Attributes: attrs()}
	summary := &metricspb.SummaryDataPoint{Attributes: attrs()}
	scope := &commonpb.InstrumentationScope{Attributes: attrs()}
	name := "codex.shell_snapshot.wait_ms"
	p := &part{signal: Metrics, msg: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: &resourcepb.Resource{},
		ScopeMetrics: []*metricspb.ScopeMetrics{{Scope: scope, Metrics: []*metricspb.Metric{
			{Name: name, Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: []*metricspb.NumberDataPoint{sum}}}},
			{Name: name, Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{gauge}}}},
			{Name: name, Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{DataPoints: []*metricspb.HistogramDataPoint{hist}}}},
			{Name: name, Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{DataPoints: []*metricspb.ExponentialHistogramDataPoint{exp}}}},
			{Name: name, Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: []*metricspb.SummaryDataPoint{summary}}}},
		}}}}}}}
	testRules.withhold(p, false, false, map[string]int{})
	for kind, got := range map[string][]*commonpb.KeyValue{"sum": sum.Attributes, "gauge": gauge.Attributes, "histogram": hist.Attributes,
		"exponential histogram": exp.Attributes, "summary": summary.Attributes} {
		if attr(got, "state") == "" {
			t.Errorf("a %s point of %s lost its state", kind, name)
		}
	}
	if attr(scope.Attributes, "state") != "" {
		t.Error("the metric's scope kept state: a scope is no metric's")
	}
}

func TestCodexSandboxAndToolFieldsAreSafeOnTheirMetrics(t *testing.T) {
	t.Parallel()
	q := func(metric, key string) FieldQuery { return FieldQuery{Site: SiteMetric, Event: metric, Key: key} }
	got := Classify(testCapturers, []FieldQuery{
		q("codex.sandbox_integrity.check", "backend"), q("codex.sandbox_integrity.check", "checker"),
		q("codex.sandbox_integrity.check", "dependency"), q("codex.sandbox_integrity.duration_ms", "backend"),
		q("codex.sandbox_integrity.preparation_ms", "backend"), q("codex.tools.registered", "exposure"),
		q("codex.tools.registered", "tool_mode"), q("codex.guardian_v2.decisions_comparison.duration_ms", "backend"),
		{Site: SiteRecord, Key: "permission_mode"},
	})
	want := []FieldClass{FieldSafe, FieldSafe, FieldSafe, FieldSafe, FieldSafe, FieldSafe, FieldSafe, FieldUnclassified, FieldSafe}
	for i := range want {
		if got[i].Class != want[i] {
			t.Errorf("query %d: %s, want %s", i, got[i].Class, want[i])
		}
	}
}
