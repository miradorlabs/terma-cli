package refdiff

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func telemetrySnapshot(t *testing.T, version, doc string) *Snapshot {
	t.Helper()
	var tel map[string]any
	if err := json.Unmarshal([]byte(doc), &tel); err != nil {
		t.Fatal(err)
	}
	return &Snapshot{Harness: "codex", Version: version, Telemetry: tel}
}

func telemetryTitles(a, b *Snapshot) []string {
	var out []string
	for _, c := range New(a, b, nil, time.Now()).Changes {
		if c.Category == "telemetry" {
			out = append(out, c.Title)
		}
	}
	return out
}

const (
	census = `{"export":{"protocol":"http/protobuf","interval_ms":{"logs":1000},"interval_batches":{"logs":1}},
	  "surfaces":{"logs/codex.api_request":{"keys":{"model":{"kinds":["text"],"class":"safe"}}},
	  "metrics/codex.turns":{"keys":{},"type":"sum","monotonic":true}}}`
	censusOnly = `{"surfaces":{"logs/codex.api_request":{"keys":{"model":{"kinds":["text"],"class":"safe"}}},
	  "metrics/codex.turns":{"keys":{}}}}`
	probeOnly = `{"export":{"protocol":"http/protobuf","interval_ms":{"logs":500},"interval_batches":{"logs":1}},
	  "surfaces":{"metrics/codex.turns":{"type":"sum","monotonic":true}}}`
)

func TestTelemetryComparesWhatBothMeasured(t *testing.T) {
	for _, tc := range []struct{ name, a, b string }{
		{"census to probe alone", census, probeOnly},
		{"probe alone to census", probeOnly, census},
		{"before the probe to census and probe", censusOnly, census},
	} {
		if got := telemetryTitles(telemetrySnapshot(t, "1", tc.a), telemetrySnapshot(t, "2", tc.b)); len(got) > 0 {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	gone := strings.Replace(census, `"logs/codex.api_request":{"keys":{"model":{"kinds":["text"],"class":"safe"}}},`, "", 1)
	if got := telemetryTitles(telemetrySnapshot(t, "1", census), telemetrySnapshot(t, "2", gone)); len(got) != 1 || !strings.Contains(got[0], "logs/codex.api_request") {
		t.Errorf("a surface both censuses measured, gone: %q", got)
	}
	monotonic := strings.Replace(probeOnly, `"monotonic":true`, `"monotonic":false`, 1)
	if got := telemetryTitles(telemetrySnapshot(t, "1", probeOnly), telemetrySnapshot(t, "2", monotonic)); len(got) != 1 {
		t.Errorf("a probe finding both probes measured, changed: %q", got)
	}
	more := strings.Replace(probeOnly, `"surfaces":{`, `"surfaces":{"metrics/codex.tool_calls":{"type":"sum"},`, 1)
	if got := telemetryTitles(telemetrySnapshot(t, "1", more), telemetrySnapshot(t, "2", probeOnly)); len(got) != 1 || !strings.Contains(got[0], "metrics/codex.tool_calls") {
		t.Errorf("a surface both probes, and no census, listed, gone: %q", got)
	}
	unseen := strings.Replace(census, `"keys":{},"type":"sum","monotonic":true`, `"keys":{}`, 1)
	for _, pair := range [][2]string{{census, unseen}, {unseen, census}} {
		if got := telemetryTitles(telemetrySnapshot(t, "1", pair[0]), telemetrySnapshot(t, "2", pair[1])); len(got) > 0 {
			t.Errorf("a surface one probe alone saw, both censuses listing it: %q", got)
		}
	}
	newKey := strings.Replace(censusOnly, `"keys":{}`, `"keys":{"turn":{"kinds":["int"],"class":"safe"}}`, 1)
	if got := telemetryTitles(telemetrySnapshot(t, "1", census), telemetrySnapshot(t, "2", newKey)); len(got) != 1 {
		t.Errorf("a key both censuses measured, new, beside a probe one did not run: %q", got)
	}
}

func TestExportIntervalNeedsSeveralBatches(t *testing.T) {
	const noInterval = `{"export":{"protocol":"http/protobuf"},"surfaces":{"metrics/m":{"type":"sum"}}}`
	export := func(ms, batches int) string {
		b, _ := json.Marshal(map[string]any{"export": map[string]any{"protocol": "http/protobuf",
			"interval_ms": map[string]int{"logs": ms}, "interval_batches": map[string]int{"logs": batches}},
			"surfaces": map[string]any{"metrics/m": map[string]any{"type": "sum"}}})
		return string(b)
	}
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{export(1000, 1), export(500, 1), 0},
		{export(1000, 3), export(500, 1), 0},
		{export(1000, 3), export(1000, 5), 0},
		{export(1000, 3), export(500, 4), 1},
		{export(1000, 2), export(500, 2), 1},
		{export(1000, 2), export(500, 1), 0},
		{export(1000, 1), noInterval, 0},
		{noInterval, export(1000, 1), 0},
		{export(1000, 3), noInterval, 0},
	} {
		if got := telemetryTitles(telemetrySnapshot(t, "1", tc.a), telemetrySnapshot(t, "2", tc.b)); len(got) != tc.want {
			t.Errorf("%s → %s: %q, want %d changes", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestLogsOnlyProbeMeasuredTheExport(t *testing.T) {
	logsProbe := `{"export":{"protocol":"http/protobuf"},"surfaces":{"logs/codex.api_request":{}}}`
	var tel map[string]any
	if err := json.Unmarshal([]byte(logsProbe), &tel); err != nil {
		t.Fatal(err)
	}
	if census, probe := TelemetryMeasured(tel); census || !probe {
		t.Errorf("TelemetryMeasured = census %v, probe %v; want the probe alone", census, probe)
	}
	asJSON := strings.Replace(logsProbe, "http/protobuf", "http/json", 1)
	if got := telemetryTitles(telemetrySnapshot(t, "1", logsProbe), telemetrySnapshot(t, "2", asJSON)); len(got) != 1 {
		t.Errorf("an export both probes measured, changed: %q", got)
	}
}
