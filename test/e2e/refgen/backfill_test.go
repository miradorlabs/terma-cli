package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

func publishedBuilds(t *testing.T, builds ...e2e.Profile) string {
	t.Helper()
	dir := t.TempDir()
	for i, p := range builds {
		n := night{now: time.Date(2026, 12, 1+i, 5, 0, 0, 0, time.UTC), profiles: []e2e.Profile{p}}
		if _, err := publish(dir, n, options{}); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRediffComparesPublishedPairsAgain(t *testing.T) {
	dir := publishedBuilds(t,
		claudeProfile("2.1.1", "Be brief.", []string{"Bash"}, "a-2025", ""),
		claudeProfile("2.1.2", "Be thorough.", []string{"Bash"}, "a-2025", ""),
		claudeProfile("2.1.3", "Be thorough and kind.", []string{"Bash"}, "a-2025", ""))
	stale := filepath.Join(dir, "claude", "diffs", "2.1.1..2.1.2.json")
	var want Diff
	if err := readJSON(stale, &want); err != nil {
		t.Fatal(err)
	}
	if len(want.Changes) == 0 {
		t.Fatal("the builds do not differ")
	}
	was := want
	was.Changes = slices.Clone(want.Changes)
	was.Changes[0].Title = "Injected context changed (+1798 −1798 chars)"
	was.Changes[0].Source = &SourceNote{Gone: true}
	was.Changes = append(was.Changes, refdiff.Change{ID: "filesystem.gone", Category: "filesystem", Title: "No longer told"})
	was.Summary.Changes++
	was.Changelog = refdiff.BoundedNote("https://example.com", "- Kept")
	if err := writeJSON(stale, &was); err != nil {
		t.Fatal(err)
	}
	before := treeBytes(t, dir)
	at := night{now: time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)}

	if _, err := publish(dir, at, options{}); err != nil {
		t.Fatal(err)
	}
	var got Diff
	if err := readJSON(stale, &got); err != nil {
		t.Fatal(err)
	}
	if got.Changes[0].Title != was.Changes[0].Title {
		t.Fatal("a published diff was recomputed unasked")
	}

	news, err := publish(dir, at, options{rediff: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(news) != 0 {
		t.Errorf("announced %d builds", len(news))
	}
	got = Diff{}
	if err := readJSON(stale, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Changes) != len(want.Changes) || got.Summary.Changes != want.Summary.Changes || got.Changes[0].Title != want.Changes[0].Title {
		t.Errorf("recomputed = %+v, want %+v", got.Changes, want.Changes)
	}
	if got.Changelog == nil || got.Changelog.Text != "- Kept" || got.Changes[0].Source == nil || !got.Changes[0].Source.Gone {
		t.Errorf("lost the changelog or a source link: %+v, %+v", got.Changelog, got.Changes[0].Source)
	}
	after := treeBytes(t, dir)
	for path, data := range before {
		pages := strings.Contains(path, "/diffs/") || strings.Contains(path, "/versions/")
		if pages && !strings.HasSuffix(path, "2.1.1..2.1.2.json") && after[path] != data {
			t.Errorf("%s changed though nothing in it did", path)
		}
	}
}

func TestFlagsAreAddedToThePublishedBuildAlone(t *testing.T) {
	exe := func(version, flags string) string {
		path := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(path, fmt.Appendf(nil, "%-80s", "Remote Control v"+version+"Code "+flags), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	one, two := exe("2.1.1", "tengu_kind_orbittengu_x"), exe("2.1.2", "tengu_kind_orbittengu_staged_suttontengu_x")
	facts := func(path string) string {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf(`{"form":"executable","size_bytes":%d}`, info.Size())
	}
	dir := publishedBuilds(t, buildProfile("2.1.1", facts(one)), buildProfile("2.1.2", facts(two)))
	page := filepath.Join(dir, "claude", "versions", "2.1.2.json")
	var before Snapshot
	if err := readJSON(page, &before); err != nil {
		t.Fatal(err)
	}

	for why, arg := range map[string]string{
		"the published build":     "claude=2.1.2=" + exe("2.1.2", strings.Repeat("x", 80)),
		"does not name":           "claude=2.1.2=" + exe("2.1.9", "tengu_kind_orbittengu_staged_suttontengu_x"),
		"name the version":        "claude=2.1.2=" + exe("2.1.23", "tengu_kind_orbittengu_staged_suttontengu"),
		"no such file":            "claude=2.1.7=" + two,
		"version":                 "claude=../2.1.2=" + two,
		"want harness=version=pa": "claude=2.1.2",
	} {
		if err := addFlags(dir, []string{arg}); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v, want %q", arg, err, why)
		}
	}

	if err := addFlags(dir, []string{"claude=2.1.1=" + one, "claude=2.1.2=" + two}); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(dir, night{now: time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)}, options{}); err != nil {
		t.Fatal(err)
	}
	var after Snapshot
	if err := readJSON(page, &after); err != nil {
		t.Fatal(err)
	}
	if after.Binary["internal_flag_stems"] == nil {
		t.Fatal("no flags on the page")
	}
	delete(after.Binary, "internal_flags")
	delete(after.Binary, "internal_flag_stems")
	if a, b := jsonOf(before), jsonOf(after); !reflect.DeepEqual(a, b) {
		t.Errorf("more than the flags changed:\n%v\n%v", a, b)
	}
	var d Diff
	if err := readJSON(filepath.Join(dir, "claude", "diffs", "2.1.1..2.1.2.json"), &d); err != nil {
		t.Fatal(err)
	}
	if d.Summary.Changes != 0 || d.Build == nil || d.Build.InternalFlags == nil || !slices.Equal(d.Build.InternalFlags.Added, []string{"tengu_staged_sutton"}) {
		t.Errorf("diff = %+v, build = %+v", d.Summary, d.Build)
	}
}

func TestRediffKeepsACompareLinkItCannotMake(t *testing.T) {
	dir := publishedBuilds(t,
		e2e.Profile{Harness: "gemini", Version: "0.1.0", Platform: "darwin/arm64", Binary: json.RawMessage(`{"form":"package","runtime":"node 20"}`)},
		e2e.Profile{Harness: "gemini", Version: "0.2.0", Platform: "darwin/arm64", Binary: json.RawMessage(`{"form":"package","runtime":"node 22"}`)})
	path := filepath.Join(dir, "gemini", "diffs", "0.1.0..0.2.0.json")
	var d Diff
	if err := readJSON(path, &d); err != nil {
		t.Fatal(err)
	}
	if d.Source != nil {
		t.Skip("gemini has a source again: name a harness without one")
	}
	const link = "https://example.com/compare/v0.1.0...v0.2.0"
	d.Source, d.Changes[0].Title = &DiffSource{Compare: link}, "Told the old way"
	if err := writeJSON(path, &d); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(dir, night{now: time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)}, options{rediff: true}); err != nil {
		t.Fatal(err)
	}
	var got Diff
	if err := readJSON(path, &got); err != nil {
		t.Fatal(err)
	}
	if got.Changes[0].Title == "Told the old way" {
		t.Fatal("not compared again")
	}
	if got.Source == nil || got.Source.Compare != link {
		t.Errorf("source = %+v, want the link it had", got.Source)
	}
}

func TestNamesMaskedAlikeAreMerged(t *testing.T) {
	seen := func(count float64) any { return map[string]any{"count": count} }
	got := walkStrings(map[string]any{
		"snapshot-zsh-abcdefghijkl.sh": seen(1), "snapshot-zsh-mnopqrstuvwx.sh": seen(2), "settings.json": seen(4),
	}, refdiff.Steady)
	want := map[string]any{"snapshot-zsh-<id>.sh": seen(3), "settings.json": seen(4)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestFlagsOfADesktopAppAreItsAgents(t *testing.T) {
	data := []byte("Remote Control v2.1.2Code tengu_staged_suttontengu_x")
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	p := buildProfile("19.1.0", fmt.Sprintf(`{"form":"executable","size_bytes":%d,"agent":{"version":"2.1.2"}}`, len(data)))
	p.Harness = "claude-desktop"
	dir := publishedBuilds(t, p)
	if err := addFlags(dir, []string{"claude-desktop=19.1.0=" + path}); err != nil {
		t.Fatal(err)
	}
	var s Snapshot
	if err := readJSON(filepath.Join(dir, "claude-desktop", "versions", "19.1.0.json"), &s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.Binary["internal_flags"], []any{"tengu_staged_sutton"}) {
		t.Errorf("flags = %v", s.Binary["internal_flags"])
	}
}

func TestSilentRunLeavesAWaitingPostWaiting(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 1, 5, 0, 0, 0, time.UTC)
	run := func(n night, opt options) []Announcement {
		t.Helper()
		at = at.Add(time.Hour)
		n.now, opt.site = at, "https://terma.ai"
		news, err := publish(dir, n, opt)
		if err != nil {
			t.Fatal(err)
		}
		return news
	}
	id := buildID{"claude", "1.0.1"}
	run(night{profiles: []e2e.Profile{claudeProfile("1.0.0", "Before", nil, "", "")}}, options{})
	run(night{attempted: []buildID{id}, profiles: []e2e.Profile{claudeProfile("1.0.1", "Be brief.", []string{"Bash"}, "", "")}}, options{})
	ready := night{history: []HistoryEntry{{Harness: "claude", Version: "1.0.1", Capability: "relay.telemetry", Result: "pass"}}}

	if news := run(ready, options{rediff: true, silent: true}); len(news) != 0 {
		t.Fatalf("a silent run announced %+v", news)
	}
	var s Snapshot
	if err := readJSON(filepath.Join(dir, "claude", "versions", "1.0.1.json"), &s); err != nil {
		t.Fatal(err)
	}
	if !s.Capture.PendingPost || s.Capture.AnnouncedAt != nil {
		t.Fatalf("a silent run took the post for made: %+v", s.Capture)
	}
	if news := run(night{}, options{}); len(news) != 1 || news[0].Version != "1.0.1" {
		t.Fatalf("the next run announced %+v", news)
	}
}
