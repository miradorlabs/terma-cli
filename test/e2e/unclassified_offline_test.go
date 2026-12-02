package e2e

import (
	"slices"
	"testing"
)

func TestUnclassifiedIsANoteInTheNightly(t *testing.T) {
	t.Setenv("TERMA_E2E_UNCLASSIFIED", "note")
	const key = "terma_e2e_self_test_key"
	reportMu.Lock()
	before, had := reportNotes[UnclassifiedNotes]
	before = slices.Clone(before)
	reportMu.Unlock()
	t.Cleanup(func() {
		reportMu.Lock()
		defer reportMu.Unlock()
		if had {
			reportNotes[UnclassifiedNotes] = before
		} else {
			delete(reportNotes, UnclassifiedNotes)
		}
	})
	failUnclassified(t, map[string]int{"unclassified." + key: 2, "forwarded.logs": 3})
	reportMu.Lock()
	notes := slices.Clone(reportNotes[UnclassifiedNotes])
	reportMu.Unlock()
	if !slices.Contains(notes, UnclassifiedNote("", key)) {
		t.Errorf("notes %q: the unclassified key is not noted", notes)
	}
}

func TestUnclassifiedNotesNameTheHarness(t *testing.T) {
	unrestricted(t)
	t.Cleanup(func() {
		compatMu.Lock()
		delete(scenarios, t.Name()+"/v1.0.0")
		compatMu.Unlock()
	})
	t.Run("v1.0.0", func(t *testing.T) {
		scenarioOf(t, "codex")
		t.Run("withheld", func(t *testing.T) {
			if h := harnessOf(t); h != "codex" {
				t.Errorf("harness %q, want codex", h)
			}
		})
	})
	if h := harnessOf(t); h != "" {
		t.Errorf("harness %q above the scenario, want none", h)
	}
	for _, c := range []struct{ note, harness, key string }{
		{UnclassifiedNote("codex", "state"), "codex", "state"},
		{UnclassifiedNote("claude-desktop", "state"), "claude-desktop", "state"},
		{UnclassifiedNote("", "resource/host.id"), "", "resource/host.id"},
		{UnclassifiedNote("", "(and more: unclassified_overflow)"), "", "(and more: unclassified_overflow)"},
	} {
		if h, k := ParseUnclassifiedNote(c.note); h != c.harness || k != c.key {
			t.Errorf("%q parses to %q, %q; want %q, %q", c.note, h, k, c.harness, c.key)
		}
	}
}
