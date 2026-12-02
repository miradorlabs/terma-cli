//go:build unix

package hookmgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSameHookEntryMatchesTheSameBinary(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "profile", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "terma")
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "terma")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	entry := func(terma string) json.RawMessage {
		return json.RawMessage(`{"hooks":[{"type":"command","command":` + jsonString(UserHookCommand(terma)("stop")) + `}]}`)
	}
	for _, c := range [][2]string{{target, link}, {link, "terma"}, {"terma", target}} {
		if !SameHookEntry(entry(c[0]), entry(c[1])) {
			t.Errorf("SameHookEntry(%q, %q) = false", c[0], c[1])
		}
	}
	store := "/nix/store/abc-terma/bin/terma"
	if SameHookEntry(entry(store), entry(link)) {
		t.Error("a Nix store hook counted as current")
	}

	root := t.TempDir()
	g, err := Group("Stop", "", map[string]string{"type": "command", "command": UserHookCommand(link)("stop")})
	if err != nil {
		t.Fatal(err)
	}
	bare, err := Group("Stop", "", map[string]string{"type": "command", "command": UserHookCommand("terma")("stop")})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := MergeEventHooks(root, HooksFile{Path: "hooks.json"}, []EventHook{bare}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	plan, err = MergeEventHooks(root, HooksFile{Path: "hooks.json"}, []EventHook{g}, true)
	if err != nil || !plan.Empty() {
		t.Fatalf("a bare-name hook for the same terma was rewritten: %+v %v", plan, err)
	}
}
