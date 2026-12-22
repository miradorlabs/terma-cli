package main

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

func buildProfile(version, facts string) e2e.Profile {
	p := claudeProfile(version, "Be brief.", []string{"Bash"}, "a-2025", "")
	p.Binary = json.RawMessage(facts)
	return p
}

func TestQuietReleaseSaysWhatItsBuildDid(t *testing.T) {
	dir := t.TempDir()
	at := func(day int) time.Time { return time.Date(2026, 12, day, 5, 0, 0, 0, time.UTC) }
	first := night{now: at(21), profiles: []e2e.Profile{buildProfile("2.1.354",
		`{"form":"executable","size_bytes":339628400,"internal_flags":["tengu_kind_orbit"],"internal_flag_stems":"kind_orb"}`)}}
	second := night{now: at(22), profiles: []e2e.Profile{buildProfile("2.1.355",
		`{"form":"executable","size_bytes":339611984,"internal_flags":["tengu_kind_orbit","tengu_staged_sutton"],"internal_flag_stems":"kind_orb staged_sut"}`)}}
	for _, n := range []night{first, second} {
		if _, err := publish(dir, n, options{}); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "claude", "diffs", "2.1.354..2.1.355.json")
	var d Diff
	if err := readJSON(path, &d); err != nil {
		t.Fatal(err)
	}
	d.Build = nil
	d.Changelog = refdiff.BoundedNote("https://example.com", "- Bug fixes and reliability improvements")
	if err := writeJSON(path, &d); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(dir, night{now: at(23)}, options{}); err != nil {
		t.Fatal(err)
	}
	var idx HarnessIndex
	if err := readJSON(filepath.Join(dir, "claude", "index.json"), &idx); err != nil {
		t.Fatal(err)
	}
	e := idx.Versions[0]
	if e.Changes != 0 || e.Note != "Bug fixes and reliability improvements" || e.Build == nil {
		t.Fatalf("entry = %+v", e)
	}
	if got := *e.Build.SizeBytes; got != (refdiff.SizeStep{Before: 339628400, After: 339611984}) {
		t.Errorf("size = %+v", got)
	}
	if got := e.Build.InternalFlags; len(got.Added) != 1 || got.Added[0] != "tengu_staged_sutton" || len(got.Removed) != 0 {
		t.Errorf("internal flags = %+v", got)
	}
	if idx.Versions[1].Build != nil || idx.Versions[1].Note != "" {
		t.Errorf("the first build was compared with something: %+v", idx.Versions[1])
	}
}
