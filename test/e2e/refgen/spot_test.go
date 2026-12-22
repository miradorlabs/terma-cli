package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func spotBuilds(t *testing.T, published []string, builds map[string][]string, asked ...string) ([]Spotted, string) {
	t.Helper()
	dir := t.TempDir()
	if published != nil {
		index := HarnessIndex{}
		for _, v := range published {
			index.Versions = append(index.Versions, VersionEntry{Version: v})
		}
		if err := writeJSON(filepath.Join(dir, "claude", "index.json"), index); err != nil {
			t.Fatal(err)
		}
	}
	var warned bytes.Buffer
	sp := spotter{
		listed: &listedModels{vendors: map[string]string{"anthropic": "Anthropic"}, ids: map[string]bool{"claude-opus-5-5": true}},
		models: func(harness, version string) ([]string, error) {
			if ids := builds[version]; harness == "claude" && ids != nil {
				return ids, nil
			}
			return nil, errors.New("no such build")
		},
		warn: &warned,
	}
	var ids []buildID
	for _, v := range asked {
		ids = append(ids, buildID{"claude", v})
	}
	found, err := sp.spot(dir, append(ids, buildID{"pi", "1.0.0"}))
	if err != nil {
		t.Fatal(err)
	}
	return found, warned.String()
}

func spottedIDs(found []Spotted) []string {
	var out []string
	for _, s := range found {
		for _, m := range s.Unlisted {
			out = append(out, s.Version+" "+m.ID)
		}
	}
	return out
}

func TestSpotsANewModelOnce(t *testing.T) {
	builds := map[string][]string{
		"2.1.9":  {"claude-opus-5-5", "claude-opus-1-0"},
		"2.1.10": {"claude-opus-5-5", "claude-opus-1-0", "claude-opus-5-6", "claude-sonnet-5-6"},
		"2.1.11": {"claude-opus-5-5-20260901", "claude-opus-5-6-20261221", "claude-ember-1"},
	}
	found, _ := spotBuilds(t, []string{"2.1.9", "2.1.8"}, builds, "2.1.11", "2.1.10")
	want := []string{"2.1.10 claude-opus-5-6", "2.1.10 claude-sonnet-5-6", "2.1.11 claude-ember-1"}
	if got := spottedIDs(found); !slices.Equal(got, want) {
		t.Fatalf("spotted %v, want %v", got, want)
	}
	if s := found[0]; s.Previous != "2.1.9" || s.URL != "https://www.npmjs.com/package/@anthropic-ai/claude-code/v/2.1.10" {
		t.Errorf("spotted %+v", s)
	}
	text := found[0].Slack.Blocks[0].Text.Text
	if !strings.Contains(text, "New models in Claude Code 2.1.10") || !strings.Contains(text, "`claude-opus-5-6`, not yet in Anthropic's docs") {
		t.Errorf("Slack leads with %q", text)
	}
	if found, _ := spotBuilds(t, []string{"2.1.11", "2.1.9"}, builds, "2.1.10", "2.1.11"); len(found) != 0 {
		t.Errorf("a published build, or a backport to one, was news again: %+v", found)
	}
}

func TestSpotClaimsNothingItCannotCompare(t *testing.T) {
	named := map[string][]string{"1.0.1": {"claude-opus-5-6"}}
	if found, warned := spotBuilds(t, nil, named, "1.0.1"); len(found) != 0 || !strings.Contains(warned, "no published build") {
		t.Errorf("without a published build: %+v, %q", found, warned)
	}
	if found, warned := spotBuilds(t, []string{"1.0.0"}, named, "1.0.1"); len(found) != 0 || !strings.Contains(warned, "claude 1.0.0") {
		t.Errorf("without the build before: %+v, %q", found, warned)
	}
	var warned bytes.Buffer
	if found, err := (spotter{warn: &warned}).spot(t.TempDir(), []buildID{{"claude", "1.0.1"}}); err != nil || found == nil || len(found) != 0 || warned.Len() == 0 {
		t.Errorf("without the list: %+v, %v, %q", found, err, warned.String())
	}
	named["1.0.0"] = []string{"claude-opus-5-5"}
	found, unread := spotBuilds(t, []string{"1.0.0"}, map[string][]string{"1.0.0": named["1.0.0"], "1.0.2": named["1.0.1"]}, "1.0.1", "1.0.2")
	if got := spottedIDs(found); !slices.Equal(got, []string{"1.0.2 claude-opus-5-6"}) || found[0].Previous != "1.0.0" || !strings.Contains(unread, "claude 1.0.1") {
		t.Errorf("one unreadable build hid the next: %+v, %q", found, unread)
	}
}
