package main

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
)

func TestPartialCensusesKeepTheWholeOne(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{
		field("0.160.0", "logs/codex.api_request", "model", "safe", day),
		field("0.160.0", "logs/codex.api_request", "retry_reason", "safe", day),
	}, nil)
	night := func(i int) time.Time { return day.Add(time.Duration(i) * 24 * time.Hour) }
	for i := 1; i <= keepCensuses; i++ {
		v := fmt.Sprintf("0.16%d.0", i)
		partial := map[string]bool{"codex\x00" + v: true}
		mergeFields(&cat, []e2e.FieldRow{field(v, "logs/codex.api_request", "model", "safe", night(i))}, partial)
	}
	if !slices.ContainsFunc(cat.Fields, func(f FieldEntry) bool { return f.Key == "retry_reason" }) {
		t.Fatal("partial censuses pruned a key the last whole census saw")
	}
	if whole, ok := cat.lastWhole("codex", "0.170.0"); !ok || whole.Version != "0.160.0" {
		t.Fatalf("last whole census %+v, %v", whole, ok)
	}
	tonight := []e2e.FieldRow{field("0.170.0", "logs/codex.api_request", "model", "safe", night(9))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.170.0"}})
	_, _, hs := fieldDrift(cat, tonight, ran, night(9))
	if len(hs[0].Removed) != 1 || hs[0].Removed[0].Key != "retry_reason" {
		t.Errorf("removed %+v, want retry_reason, judged against the last whole census", hs[0].Removed)
	}
	mergeFields(&cat, tonight, ran.failed)
	if _, _, hs = fieldDrift(cat, tonight, ran, night(10)); len(hs[0].Removed) != 0 {
		t.Errorf("a re-run of a build censused whole reported %+v removed again", hs[0].Removed)
	}
}

func TestAPartialBuildIsJudgedWhenWhole(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{
		field("0.161.0", "logs/codex.api_request", "model", "safe", day),
		field("0.161.0", "logs/codex.api_request", "retry_reason", "safe", day),
	}, nil)
	tonight := []e2e.FieldRow{field("0.162.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour))}
	failed := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.162.0", Failed: true}})
	if _, _, hs := fieldDrift(cat, tonight, failed, day.Add(24*time.Hour)); !hs[0].Partial || len(hs[0].Removed) != 0 {
		t.Fatalf("partial night: %+v", hs[0])
	}
	mergeFields(&cat, tonight, failed.failed)
	passed := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.162.0"}})
	if _, _, hs := fieldDrift(cat, tonight, passed, day.Add(48*time.Hour)); len(hs[0].Removed) != 1 {
		t.Errorf("whole night: removed %+v, want retry_reason", hs[0].Removed)
	}
}

func TestARemovalAcrossPartialBuilds(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	night := func(i int) time.Time { return day.Add(time.Duration(i) * 24 * time.Hour) }
	both := func(v string, at time.Time) []e2e.FieldRow {
		return []e2e.FieldRow{field(v, "logs/codex.api_request", "model", "safe", at), field(v, "logs/codex.api_request", "attempt", "safe", at)}
	}
	var cat Catalog
	mergeFields(&cat, both("0.150.0", night(0)), nil)
	for i := 1; i <= keepVersions; i++ {
		v := fmt.Sprintf("0.15%d.0", i)
		mergeFields(&cat, both(v, night(i)), map[string]bool{"codex\x00" + v: true})
	}
	tonight := []e2e.FieldRow{field("0.160.0", "logs/codex.api_request", "model", "safe", night(9))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.160.0"}})
	_, _, hs := fieldDrift(cat, tonight, ran, night(9))
	h := hs[0]
	if len(h.Removed) != 1 || h.Removed[0].Key != "attempt" {
		t.Errorf("removed %+v, want attempt", h.Removed)
	}
	if h.Previous != "0.155.0" || h.Since != "0.150.0" || !strings.Contains(h.headline(), "(was 0.155.0; judged against 0.150.0's earlier nights, not censused tonight)") {
		t.Errorf("previous %s, since %s, headline %q", h.Previous, h.Since, h.headline())
	}
}

func TestAKeyOnlyAPartialRunSawIsNotRemoved(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.150.0", "logs/codex.api_request", "model", "safe", day)}, nil)
	mergeFields(&cat, []e2e.FieldRow{
		field("0.151.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)),
		field("0.151.0", "logs/codex.api_request", "error.message", "prompt", day.Add(24*time.Hour)),
	}, map[string]bool{"codex\x000.151.0": true})
	tonight := []e2e.FieldRow{field("0.152.0", "logs/codex.api_request", "model", "safe", day.Add(48*time.Hour))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.152.0"}})
	if _, _, hs := fieldDrift(cat, tonight, ran, day.Add(48*time.Hour)); len(hs[0].Removed) != 0 {
		t.Errorf("removed %+v: only a failed run sent it", hs[0].Removed)
	}
}

func TestTenPartialBuildsKeepAKeyTheWholeCensusSaw(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	night := func(i int) time.Time { return day.Add(time.Duration(i) * 24 * time.Hour) }
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.150.0", "logs/codex.api_request", "model", "safe", night(0)),
		field("0.150.0", "logs/codex.api_request", "attempt", "safe", night(0))}, nil)
	for i := 1; i <= 2*keepCensuses; i++ {
		v := fmt.Sprintf("0.1%d.0", 50+i)
		rows := []e2e.FieldRow{field(v, "logs/codex.api_request", "model", "safe", night(i))}
		if i <= keepCensuses {
			rows = append(rows, field(v, "logs/codex.api_request", "attempt", "safe", night(i)))
		}
		mergeFields(&cat, rows, map[string]bool{"codex\x00" + v: true})
	}
	if !slices.ContainsFunc(cat.Fields, func(f FieldEntry) bool { return f.Key == "attempt" && slices.Contains(f.Whole, "0.150.0") }) {
		t.Fatalf("attempt, or its whole build, pruned: %+v", cat.Fields)
	}
	tonight := []e2e.FieldRow{field("0.170.0", "logs/codex.api_request", "model", "safe", night(20))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.170.0"}})
	if _, _, hs := fieldDrift(cat, tonight, ran, night(20)); len(hs[0].Removed) != 1 || hs[0].Removed[0].Key != "attempt" {
		t.Errorf("removed %+v, want attempt", hs[0].Removed)
	}
}

func TestAWholeBuildTakesNothingFromItsFailedNight(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	night := func(i int) time.Time { return day.Add(time.Duration(i) * 24 * time.Hour) }
	failedRun := []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", night(1)),
		field("0.163.0", "logs/codex.api_request", "error.message", "prompt", night(1)),
		field("0.163.0", "logs/codex.stream_error", "reason", "safe", night(1))}
	wholeRun := []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", night(2))}
	failed := map[string]bool{"codex\x000.163.0": true}
	for _, order := range []string{"failed first", "whole first"} {
		var cat Catalog
		mergeFields(&cat, []e2e.FieldRow{field("0.162.0", "logs/codex.api_request", "model", "safe", night(0))}, nil)
		if order == "failed first" {
			mergeFields(&cat, failedRun, failed)
			mergeFields(&cat, wholeRun, nil)
		} else {
			mergeFields(&cat, wholeRun, nil)
			mergeFields(&cat, failedRun, failed)
		}
		tonight := []e2e.FieldRow{field("0.164.0", "logs/codex.api_request", "model", "safe", night(3))}
		ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0"}})
		_, _, hs := fieldDrift(cat, tonight, ran, night(3))
		if h := hs[0]; len(h.Removed)+len(h.Unseen) != 0 {
			t.Errorf("%s: removed %+v, unseen %+v: only the failed run sent them", order, h.Removed, h.Unseen)
		}
	}
}

func TestWhatAWholeCensusFirstReachesIsNew(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", day)}, nil)
	mergeFields(&cat, []e2e.FieldRow{field("0.164.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour))},
		map[string]bool{"codex\x000.164.0": true})
	tonight := []e2e.FieldRow{
		field("0.164.0", "logs/codex.api_request", "model", "safe", day.Add(48*time.Hour)),
		field("0.164.0", "logs/codex.api_request", "reached_whole", "safe", day.Add(48*time.Hour)),
		field("0.165.0", "logs/codex.api_request", "model", "safe", day.Add(48*time.Hour)),
	}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0"}, {Harness: "codex", Version: "0.165.0", Failed: true}})
	_, _, hs := fieldDrift(cat, tonight, ran, day.Add(48*time.Hour))
	if a := hs[0].Added; len(a) != 1 || a[0].Key != "reached_whole" {
		t.Errorf("added %+v, want reached_whole", a)
	}
}

func TestNightlyHistories(t *testing.T) {
	for seed := range int64(200) {
		rng := rand.New(rand.NewPCG(uint64(seed), 1))
		dir := t.TempDir()
		path := filepath.Join(dir, "fields.json")
		sends := [][]string{{"k0", "k1", "k2"}}
		var cat Catalog
		for n := range 20 {
			at := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC).Add(time.Duration(n) * 24 * time.Hour)
			for range rng.IntN(3) {
				keys := slices.Clone(sends[len(sends)-1])
				if len(keys) > 1 && rng.IntN(2) == 0 {
					i := rng.IntN(len(keys))
					keys = slices.Delete(keys, i, i+1)
				}
				keys = append(keys, fmt.Sprintf("k%d_%d", n, len(sends)))
				sends = append(sends, keys)
			}
			var rows []e2e.FieldRow
			var runs []e2e.CensusRun
			truly := map[string][]string{}
			for b := max(0, len(sends)-3); b < len(sends); b++ {
				v := fmt.Sprintf("0.%d.0", 100+b)
				if rng.IntN(10) == 0 {
					continue
				}
				failed := rng.IntN(4) == 0
				truly[v] = sends[b]
				runs = append(runs, e2e.CensusRun{Harness: "codex", Version: v, Failed: failed})
				for _, k := range sends[b] {
					if !failed || rng.IntN(2) == 0 {
						rows = append(rows, field(v, "logs/codex.api_request", k, "safe", at))
					}
				}
				if failed {
					rows = append(rows, field(v, "logs/codex.api_request", "error.message", "prompt", at))
				}
			}
			ran := censusRan(runs)
			_, _, hs := fieldDrift(cat, rows, ran, at)
			before := map[string]bool{}
			for _, f := range cat.Fields {
				before[f.Key] = true
			}
			for _, h := range hs {
				if h.First {
					continue
				}
				said := map[string]bool{}
				for _, c := range h.Added {
					said[c.Key] = true
				}
				for _, r := range rows {
					if !before[r.Key] && !said[r.Key] {
						t.Fatalf("seed %d night %d: %s went into the catalog unsaid", seed, n, r.Key)
					}
				}
				for _, c := range h.Removed {
					in := c.In
					if in == "" {
						in = h.lastJudged()
					}
					if slices.Contains(truly[in], c.Key) || c.Key == "error.message" {
						t.Fatalf("seed %d night %d: %s said gone in %s, which sent it", seed, n, c.Key, in)
					}
				}
			}
			mergeFields(&cat, rows, ran.failed)
			if err := writeCatalog(path, cat); err != nil {
				t.Fatal(err)
			}
			cat = Catalog{}
			if err := readJSON(path, &cat); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestAChainSaysWhatCameBack(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", day),
		field("0.163.0", "logs/codex.api_request", "flaps", "safe", day)}, nil)
	tonight := []e2e.FieldRow{field("0.164.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)),
		field("0.165.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)),
		field("0.165.0", "logs/codex.api_request", "flaps", "safe", day.Add(24*time.Hour))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0"}, {Harness: "codex", Version: "0.165.0"}})
	_, _, hs := fieldDrift(cat, tonight, ran, day.Add(24*time.Hour))
	if md := (Drift{Harnesses: hs}).markdown(); !strings.Contains(md, "🔴 `-flaps` on `logs/codex.api_request` (safe) (gone in 0.164.0, back in 0.165.0)") {
		t.Errorf("drift.md:\n%s", md)
	}

	var partial Catalog
	mergeFields(&partial, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", day)}, map[string]bool{"codex\x000.163.0": true})
	two := []e2e.FieldRow{field("0.164.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)),
		field("0.164.0", "logs/codex.api_request", "dropped", "safe", day.Add(24*time.Hour)),
		field("0.165.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour))}
	_, _, hs = fieldDrift(partial, two, ran, day.Add(24*time.Hour))
	if h := hs[0]; h.Since != "0.164.0" || len(h.Removed) != 1 || h.Removed[0].Key != "dropped" {
		t.Errorf("since %s, removed %+v", h.Since, h.Removed)
	}
}

func TestABuildEveryScenarioDidNotRunIsPartial(t *testing.T) {
	ran := censusRan([]e2e.CensusRun{
		{Harness: "claude", Version: "2.1.3", Scenario: "TestClaudeInteractiveFields"},
		{Harness: "claude", Version: "2.1.3", Scenario: "TestRelayWorkloadsClaude"},
		{Harness: "claude", Version: "2.1.4", Scenario: "TestRelayWorkloadsClaude"},
		{Harness: "pi", Version: "0.84.2", Scenario: "TestRelayWorkloadsPi"},
	})
	if ran.failed["claude\x002.1.3"] || !ran.failed["claude\x002.1.4"] || ran.failed["pi\x000.84.2"] {
		t.Errorf("partial %v", ran.failed)
	}
}

func TestASometimesKeyIsJudgedByTonight(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("2.1.3", "logs/user_prompt", "prompt_length", "safe", day),
		field("2.1.3", "logs/retention_sweep", "deleted", "safe", day)}, nil)
	tonight := []e2e.FieldRow{field("2.1.3", "logs/user_prompt", "prompt_length", "safe", day.Add(24*time.Hour)),
		field("2.1.4", "logs/user_prompt", "prompt_length", "safe", day.Add(24*time.Hour))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "2.1.3"}, {Harness: "codex", Version: "2.1.4"}})
	if _, _, hs := fieldDrift(cat, tonight, ran, day.Add(24*time.Hour)); len(hs[0].Unseen)+len(hs[0].Removed) != 0 {
		t.Errorf("unseen %+v, removed %+v", hs[0].Unseen, hs[0].Removed)
	}
}

func TestANewFieldSaysItsBuild(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.164.0", "logs/codex.api_request", "model", "safe", day)}, nil)
	tonight := []e2e.FieldRow{field("0.164.0", "logs/codex.api_request", "error.message", "safe", day.Add(24*time.Hour)),
		field("0.165.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0", Failed: true}, {Harness: "codex", Version: "0.165.0"}})
	_, _, hs := fieldDrift(cat, tonight, ran, day.Add(24*time.Hour))
	if md := (Drift{Harnesses: hs}).markdown(); !strings.Contains(md, "🟢 `+error.message` on `logs/codex.api_request` (safe) (in 0.164.0)") {
		t.Errorf("drift.md:\n%s", md)
	}
}

func TestAKeyDroppedTwiceIsSaidOnce(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", day),
		field("0.163.0", "logs/codex.api_request", "flaps", "safe", day)}, nil)
	var tonight []e2e.FieldRow
	var runs []e2e.CensusRun
	for _, b := range []struct {
		v     string
		flaps bool
	}{{"0.164.0", false}, {"0.165.0", true}, {"0.166.0", false}} {
		tonight = append(tonight, field(b.v, "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)))
		if b.flaps {
			tonight = append(tonight, field(b.v, "logs/codex.api_request", "flaps", "safe", day.Add(24*time.Hour)))
		}
		runs = append(runs, e2e.CensusRun{Harness: "codex", Version: b.v})
	}
	_, _, hs := fieldDrift(cat, tonight, censusRan(runs), day.Add(24*time.Hour))
	if r := hs[0].Removed; len(r) != 1 || r[0].Key != "flaps" || r[0].In != "" {
		t.Errorf("removed %+v, want flaps once, gone in the last build", r)
	}
}

func TestCountsAndSurfacesSayTheirBuilds(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	tonight := []e2e.FieldRow{field("0.164.0", "logs/codex.api_request", "model", "safe", day),
		field("0.164.0", "logs/codex.older_only", "model", "safe", day),
		field("0.165.0", "logs/codex.api_request", "model", "safe", day)}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.164.0"}, {Harness: "codex", Version: "0.165.0"}})
	_, _, hs := fieldDrift(Catalog{}, tonight, ran, day)
	if h := hs[0]; !h.First || h.Surfaces != 2 || h.Keys != 2 {
		t.Errorf("first census: %d surfaces, %d keys", h.Surfaces, h.Keys)
	}
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", day)}, nil)
	_, _, hs = fieldDrift(cat, tonight, ran, day.Add(24*time.Hour))
	if s := hs[0].NewSurfaces; len(s) != 1 || s[0].From != "0.164.0" || !strings.Contains(surfaceLines(s, allLinks)[0], "0 new, in 0.164.0)") {
		t.Errorf("new surfaces %+v", s)
	}
}

func TestAJudgementAgainstEarlierNightsSaysSo(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("2.1.3", "logs/api_request", "model", "safe", day),
		field("2.1.3", "logs/retention_sweep", "deleted", "safe", day)}, nil)
	tonight := []e2e.FieldRow{field("2.1.3", "logs/api_request", "model", "safe", day.Add(24*time.Hour)),
		field("2.1.4", "logs/api_request", "model", "safe", day.Add(24*time.Hour))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "2.1.3", Failed: true}, {Harness: "codex", Version: "2.1.4"}})
	_, _, hs := fieldDrift(cat, tonight, ran, day.Add(24*time.Hour))
	if h := hs[0]; h.Earlier != "2.1.3" || !strings.Contains(h.headline(), "judged against 2.1.3's earlier nights, its census tonight partial") {
		t.Errorf("earlier %q, headline %q", h.Earlier, h.headline())
	}
}

func TestTheBaselineIsAllItSentTonight(t *testing.T) {
	day := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	var cat Catalog
	mergeFields(&cat, []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", day)}, nil)
	tonight := []e2e.FieldRow{field("0.163.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour)),
		field("0.163.0", "logs/codex.api_request", "reached_tonight", "safe", day.Add(24*time.Hour)),
		field("0.164.0", "logs/codex.api_request", "model", "safe", day.Add(24*time.Hour))}
	ran := censusRan([]e2e.CensusRun{{Harness: "codex", Version: "0.163.0"}, {Harness: "codex", Version: "0.164.0"}})
	if _, _, hs := fieldDrift(cat, tonight, ran, day.Add(24*time.Hour)); len(hs[0].Removed) != 1 || hs[0].Removed[0].Key != "reached_tonight" {
		t.Errorf("removed %+v, want reached_tonight", hs[0].Removed)
	}
}
