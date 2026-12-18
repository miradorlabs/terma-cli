package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
)

func TestDigestSaysWhatWasNotCensused(t *testing.T) {
	now := time.Date(2026, 10, 10, 4, 0, 0, 0, time.UTC)
	cat := Catalog{Censuses: []Census{
		{Harness: "codex", Version: "0.162.0", At: now.Add(-24 * time.Hour)},
		{Harness: "hermes", Version: "0.20.5", At: now.Add(-30 * 24 * time.Hour)},
	}}
	noCensus, missing, _ := fieldDrift(cat, nil, censusRuns{}, now)
	if d := (Drift{NoCensus: noCensus, Missing: missing}); !noCensus || d.Quiet() {
		t.Errorf("no rows: noCensus %v, quiet %v", noCensus, d.Quiet())
	}
	rows := []e2e.FieldRow{field("2.1.296", "logs/api_request", "model", "safe", now)}
	rows[0].Harness = "claude"
	noCensus, missing, hs := fieldDrift(cat, rows, censusRuns{}, now)
	d := Drift{NoCensus: noCensus, Missing: missing, Harnesses: hs}
	if noCensus || !slices.Equal(missing, []string{"Codex CLI"}) || d.Quiet() {
		t.Errorf("claude only: noCensus %v, missing %v, quiet %v", noCensus, missing, d.Quiet())
	}
	if !strings.Contains(d.markdown(), "No census this night of Codex CLI") {
		t.Errorf("the digest does not say Codex was not censused:\n%s", d.markdown())
	}
}

func TestDigestSurfacesAndReruns(t *testing.T) {
	day := time.Date(2026, 10, 9, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{
		field("0.162.0", "traces/old_fn", "code.file.path", "safe", day),
		field("0.162.0", "traces/old_fn", "busy_ns", "safe", day, e2e.KindNumber),
		field("0.162.0", "logs/codex.tool_result", "error", "prompt", day),
	}, nil)
	tonight := []e2e.FieldRow{
		field("0.162.0", "traces/new_fn", "code.file.path", "safe", day.Add(24*time.Hour)),
		field("0.162.0", "traces/new_fn", "busy_ns", "safe", day.Add(24*time.Hour), e2e.KindNumber),
		field("0.162.0", "traces/new_fn", "fresh_key", "safe", day.Add(24*time.Hour)),
	}
	_, _, hs := fieldDrift(cat, tonight, censusRuns{}, day.Add(24*time.Hour))
	h := hs[0]
	if len(h.NewSurfaces) != 1 || h.NewSurfaces[0] != (SurfaceChange{Surface: "traces/new_fn", Keys: 3, NewKeys: 1}) {
		t.Errorf("new surfaces %+v", h.NewSurfaces)
	}
	if len(h.Added) != 1 || h.Added[0].Key != "fresh_key" {
		t.Errorf("added %+v: only the key new to the harness", h.Added)
	}
	if len(h.Removed)+len(h.Unseen) != 0 {
		t.Errorf("a re-run of the same build reported removed %+v, unseen %v", h.Removed, h.Unseen)
	}
}

func TestDigestSaysTheNewestWasNotReached(t *testing.T) {
	day := time.Date(2026, 10, 9, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.162.1", "logs/codex.api_request", "model", "safe", day)}, nil)
	_, _, hs := fieldDrift(cat, []e2e.FieldRow{field("0.162.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour))}, censusRuns{}, day.Add(24*time.Hour))
	d := Drift{Harnesses: hs}
	if hs[0].Unreached != "0.162.1" || d.Quiet() || !strings.Contains(hs[0].headline(), "0.162.1, the newest censused before, was not reached") {
		t.Errorf("unreached %q, quiet %v, headline %q", hs[0].Unreached, d.Quiet(), hs[0].headline())
	}
}

func TestDigestSaysTheNewestRunWasNotReached(t *testing.T) {
	day := time.Date(2026, 10, 9, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.160.0", "logs/codex.api_request", "model", "safe", day)}, nil)
	night := day.Add(24 * time.Hour)
	ran := censusRan([]e2e.CensusRun{
		{Harness: "codex", Version: "0.161.0"},
		{Harness: "codex", Version: "0.162.0", Failed: true},
	})
	_, _, hs := fieldDrift(cat, []e2e.FieldRow{field("0.161.0", "logs/codex.api_request", "model", "safe", night)}, ran, night)
	d := Drift{Harnesses: hs}
	if hs[0].Unreached != "0.162.0" || d.Quiet() || !strings.Contains(hs[0].headline(), "0.161.0 (0.162.0, run tonight, was not reached; judged against 0.160.0's earlier nights, not censused tonight)") {
		t.Errorf("unreached %q, quiet %v, headline %q", hs[0].Unreached, d.Quiet(), hs[0].headline())
	}
	_, _, hs = fieldDrift(cat, []e2e.FieldRow{field("0.162.0", "logs/codex.api_request", "model", "safe", night)}, ran, night)
	if hs[0].Unreached != "" || !hs[0].Partial {
		t.Errorf("unreached %q, partial %v with the newest censused", hs[0].Unreached, hs[0].Partial)
	}
}

func TestDigestJudgesNoRemovalFromAPartialCensus(t *testing.T) {
	day := time.Date(2026, 10, 9, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{
		field("0.161.0", "logs/codex.api_request", "model", "safe", day),
		field("0.161.0", "logs/codex.api_request", "attempt", "safe", day),
		field("0.161.0", "logs/codex.tool_result", "tool_name", "safe", day),
	}, nil)
	night := day.Add(24 * time.Hour)
	tonight := []e2e.FieldRow{field("0.162.0", "logs/codex.api_request", "model", "safe", night)}
	for _, c := range []struct {
		result  string
		removed int
	}{{"fail", 0}, {"pass", 1}} {
		ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.162.0", Failed: c.result == "fail"}})
		_, _, hs := fieldDrift(cat, tonight, ran, night)
		h := hs[0]
		if h.Partial != (c.result == "fail") || len(h.Removed) != c.removed || len(h.Unseen) != c.removed {
			t.Errorf("%s: partial %v, removed %v, unseen %v", c.result, h.Partial, h.Removed, h.Unseen)
		}
		if c.result == "fail" && (!strings.Contains(h.headline(), "census partial (a scenario failed), nothing judged removed") || (Drift{Harnesses: hs}).Quiet()) {
			t.Errorf("a partial census: %q", h.headline())
		}
	}
}

func TestDigestEscapesWhatHarnessesName(t *testing.T) {
	d := Drift{GeneratedAt: time.Date(2026, 10, 10, 4, 0, 0, 0, time.UTC), Harnesses: []HarnessDrift{{Harness: "codex", Name: "Codex CLI", Version: "1", Previous: "1",
		Added: []FieldChange{{Surface: "logs/<x|y>", Key: "a&b"}}}}}
	data, _ := json.Marshal(d.slack())
	if !strings.Contains(string(data), "a\\u0026amp;b") || !strings.Contains(string(data), "\\u0026lt;x|y\\u0026gt;") {
		t.Errorf("slack text not escaped: %s", data)
	}
	if got := tableCell("a|b"); got != `a\|b` {
		t.Errorf("tableCell = %q", got)
	}
}

func TestDigestSaysAnUncensusedHarnessThatRanIsMissing(t *testing.T) {
	now := time.Date(2026, 10, 10, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	ran := censusRan([]e2e.CensusRun{
		{Harness: "antigravity", Version: "1.6.0", Failed: true},
		{Harness: "codex", Version: "0.162.0"},
	})
	noCensus, missing, _ := fieldDrift(cat, []e2e.FieldRow{field("0.162.0", "logs/codex.api_request", "model", "safe", now)}, ran, now)
	d := Drift{NoCensus: noCensus, Missing: missing}
	if !slices.Equal(missing, []string{"Antigravity CLI"}) || d.Quiet() {
		t.Errorf("missing %v, quiet %v", missing, d.Quiet())
	}
}

func TestTheBuildJudgedAgainstIsNamed(t *testing.T) {
	h := HarnessDrift{Harness: "codex", Name: "Codex CLI", Version: "0.162.0", Previous: "0.162.0", Since: "0.161.0",
		Removed: []FieldChange{{Surface: "logs/x", Key: "k"}}}
	if got := h.headline(); !strings.HasPrefix(got, "Codex CLI 0.162.0 (judged against 0.161.0, censused whole): 1 removed field") {
		t.Errorf("headline %q", got)
	}
	h.Removed, h.Previous, h.Compare = nil, "0.162.0", "https://c"
	h.Version = "0.162.1"
	if got := h.build("new build, "); got != "0.162.1 (new build, was 0.162.0; judged against 0.161.0, censused whole, \x00https://c\x01diff\x02)" {
		t.Errorf("build %q", got)
	}
}

func TestTheNewestWholeBuildOfANightIsJudged(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	night := func(i int) time.Time { return day.Add(time.Duration(i) * 24 * time.Hour) }
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", night(0)),
		field("0.163.0", "logs/codex.api_request", "attempt", "safe", night(0))}, nil)
	tonight := []e2e.FieldRow{field("0.164.0", "logs/codex.api_request", "model", "safe", night(1)),
		field("0.165.0", "logs/codex.api_request", "model", "safe", night(1))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0"}, {Harness: "codex", Version: "0.165.0", Failed: true}})
	_, _, hs := fieldDrift(cat, tonight, ran, night(1))
	h := hs[0]
	if h.Version != "0.165.0" || h.Judged != "0.164.0" || len(h.Removed) != 1 || h.Removed[0].Key != "attempt" {
		t.Fatalf("version %s, judged %s, removed %+v", h.Version, h.Judged, h.Removed)
	}
	if !strings.Contains(h.headline(), "census partial (a scenario failed), removals judged on 0.164.0") {
		t.Errorf("headline %q", h.headline())
	}
	mergeFields(&cat, tonight, ran.failed)
	next := []e2e.FieldRow{field("0.165.0", "logs/codex.api_request", "model", "safe", night(2))}
	ran = censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.165.0"}})
	if _, _, hs = fieldDrift(cat, next, ran, night(2)); len(hs[0].Removed) != 0 || hs[0].Since != "" && hs[0].Since != "0.164.0" {
		t.Errorf("the next night: removed %+v, judged against %s", hs[0].Removed, hs[0].Since)
	}
}

func TestWhatTheJudgedBuildAddedIsNew(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	night := func(i int) time.Time { return day.Add(time.Duration(i) * 24 * time.Hour) }
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", night(0)),
		field("0.163.0", "logs/codex.old_event", "model", "safe", night(0))}, nil)
	tonight := []e2e.FieldRow{
		field("0.164.0", "logs/codex.api_request", "model", "safe", night(1)),
		field("0.164.0", "logs/codex.api_request", "newkey", "unclassified", night(1)),
		field("0.164.0", "logs/codex.new_event", "model", "safe", night(1)),
		field("0.165.0", "logs/codex.api_request", "model", "safe", night(1)),
	}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0"}, {Harness: "codex", Version: "0.165.0", Failed: true}})
	_, _, hs := fieldDrift(cat, tonight, ran, night(1))
	h := hs[0]
	keys := func(cs []FieldChange) (out []string) {
		for _, c := range cs {
			out = append(out, c.Key)
		}
		return out
	}
	if !slices.Equal(keys(h.Added), []string{"newkey"}) || !slices.Equal(keys(h.Withheld), []string{"newkey"}) ||
		len(h.NewSurfaces) != 1 || h.NewSurfaces[0].Surface != "logs/codex.new_event" || len(h.Unseen) != 1 {
		t.Fatalf("added %v, withheld %v, new surfaces %+v, unseen %+v", keys(h.Added), keys(h.Withheld), h.NewSurfaces, h.Unseen)
	}
	mergeFields(&cat, tonight, ran.failed)
	next := []e2e.FieldRow{field("0.165.0", "logs/codex.api_request", "model", "safe", night(2)),
		field("0.165.0", "logs/codex.api_request", "newkey", "unclassified", night(2)),
		field("0.165.0", "logs/codex.new_event", "model", "safe", night(2))}
	_, _, hs = fieldDrift(cat, next, censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.165.0"}}), night(2))
	if h := hs[0]; len(h.Added)+len(h.Withheld)+len(h.NewSurfaces)+len(h.Removed)+len(h.Unseen) != 0 {
		t.Errorf("the next night said it again: %+v", h)
	}
}

func TestWhatEveryNewBuildBringsIsNew(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", day)}, nil)
	tonight := []e2e.FieldRow{
		field("0.164.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)),
		field("0.164.0", "logs/codex.api_request", "from_partial", "safe", day.Add(24*time.Hour)),
		field("0.165.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)),
		field("0.165.0", "logs/codex.api_request", "from_whole", "safe", day.Add(24*time.Hour)),
		field("0.166.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)),
	}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0", Failed: true}, {Harness: "codex", Version: "0.165.0"},
		{Harness: "codex", Version: "0.166.0", Failed: true}})
	_, _, hs := fieldDrift(cat, tonight, ran, day.Add(24*time.Hour))
	var added []string
	for _, c := range hs[0].Added {
		added = append(added, c.Key)
	}
	if !slices.Equal(added, []string{"from_partial", "from_whole"}) {
		t.Errorf("added %v", added)
	}
}

func TestEachNewWholeBuildOfANightIsJudgedInTurn(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	night := func(i int) time.Time { return day.Add(time.Duration(i) * 24 * time.Hour) }
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", night(0)),
		field("0.163.0", "logs/codex.api_request", "dropped_early", "safe", night(0))}, nil)
	tonight := []e2e.FieldRow{
		field("0.164.0", "logs/codex.api_request", "model", "safe", night(1)),
		field("0.164.0", "logs/codex.api_request", "brief", "safe", night(1)),
		field("0.165.0", "logs/codex.api_request", "model", "safe", night(1)),
	}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0"}, {Harness: "codex", Version: "0.165.0"}})
	_, _, hs := fieldDrift(cat, tonight, ran, night(1))
	h := hs[0]
	var added, removed []string
	for _, c := range h.Added {
		added = append(added, c.Key)
	}
	for _, c := range h.Removed {
		removed = append(removed, c.Key+"@"+c.In)
	}
	if !slices.Equal(added, []string{"brief"}) || !slices.Equal(removed, []string{"dropped_early@0.164.0", "brief@"}) {
		t.Fatalf("added %v, removed %v", added, removed)
	}
	if md := (Drift{Harnesses: hs}).markdown(); !strings.Contains(md, "🔴 `-dropped_early` on `logs/codex.api_request` (safe) (gone in 0.164.0)") {
		t.Errorf("drift.md does not say where it went:\n%s", md)
	}
	mergeFields(&cat, tonight, ran.failed)
	next := []e2e.FieldRow{field("0.165.0", "logs/codex.api_request", "model", "safe", night(2))}
	if _, _, hs = fieldDrift(cat, next, censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.165.0"}}), night(2)); hs[0].changed() {
		t.Errorf("the next night said it again: %+v", hs[0])
	}
}

func TestAPartialFirstCensusSaysSo(t *testing.T) {
	h := HarnessDrift{Name: "Pi", Version: "0.84.2", First: true, Partial: true, Surfaces: 2, Keys: 9}
	if got := h.headline(); got != "Pi 0.84.2: first census, 2 surfaces, 9 keys, census partial (a scenario failed)" {
		t.Errorf("headline %q", got)
	}
}
