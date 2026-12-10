//go:build unix

package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func TestConfigureRelayLeavesAnEquivalentHelperAlone(t *testing.T) {
	a, path := relayAgentIn(t, `{"model":"opus","otelHeadersHelper":"my-helper.sh"}`)
	bin := filepath.Join(t.TempDir(), "profile", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "terma")
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "terma")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	configure(t, a, "linux", "terma")
	if got := readJSON(t, path)[claudeOtelHeadersHelper]; got != relayAuthHeaderCommand("terma") {
		t.Fatalf("otelHeadersHelper = %v", got)
	}

	doc := readJSON(t, path)
	if doc[claudeOtelHeadersHelper] == nil {
		t.Fatal("no helper written")
	}
	doc[claudeOtelHeadersHelper] = relayAuthHeaderCommand(link)
	spelled, err := hookmgr.MarshalJSON(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, spelled, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}

	configure(t, a, "linux", target)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(spelled) {
		t.Fatalf("an equivalent helper was rewritten:\n%s", after)
	}
	j, err := harness.LoadJournal(a.ConfigDir, name, path)
	if err != nil || j == nil {
		t.Fatalf("journal = %v, %v", j, err)
	}
	if got := j.InstalledSettings[claudeOtelHeadersHelper]; got != relayAuthHeaderCommand(link) {
		t.Errorf("journal records %q, want the spelling on disk", got)
	}
	if got := j.PreviousSettings[claudeOtelHeadersHelper]; got == nil || *got != "my-helper.sh" {
		t.Errorf("journal lost the helper to restore: %v", got)
	}

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	unconfigure(t, a)
	if got := readJSON(t, path)[claudeOtelHeadersHelper]; got != "my-helper.sh" {
		t.Errorf("teardown left otelHeadersHelper = %v, want the user's helper back", got)
	}
}

func TestConfigureRelayRewritesANixStoreHelper(t *testing.T) {
	store := "/nix/store/0000000000000000000000000000000-terma/bin/terma"
	a, path := relayAgentIn(t, `{"otelHeadersHelper":`+jsonString(relayAuthHeaderCommand(store))+`}`)
	configure(t, a, "linux", relayTerma)
	if got := readJSON(t, path)[claudeOtelHeadersHelper]; got != relayAuthHeaderCommand(relayTerma) {
		t.Errorf("otelHeadersHelper = %v, want the store path replaced", got)
	}
}
