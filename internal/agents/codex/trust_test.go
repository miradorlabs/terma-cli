package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func userHooked(t *testing.T) (codexHome, hooksFile string) {
	t.Helper()
	return userHookedWith(t, testCommand)
}

func userHookedWith(t *testing.T, command func(string) string) (codexHome, hooksFile string) {
	t.Helper()
	codexHome, _ = filepath.EvalSymlinks(t.TempDir())
	t.Setenv("CODEX_HOME", codexHome)
	plan, err := planUserHooks(codexHome, command, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(codexHome, plan); err != nil {
		t.Fatal(err)
	}
	return codexHome, filepath.Join(codexHome, "hooks.json")
}

func TestUserHooksTrustedFollowsTheRecordedHashes(t *testing.T) {
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	if present, _, err := (Agent{}).UserHooksTrusted(); err != nil || present {
		t.Fatalf("no hooks file: present %v, %v", present, err)
	}
	write := func(terma string) {
		t.Helper()
		plan, err := planUserHooks(codexHome, hookmgr.UserHookCommand(terma), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(codexHome, plan); err != nil {
			t.Fatal(err)
		}
	}
	write("/opt/terma/bin/terma")
	if present, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || !present || trusted {
		t.Fatalf("fresh hooks: present %v trusted %v, %v", present, trusted, err)
	}
	hooksFile := filepath.Join(codexHome, "hooks.json")
	entries, err := termaEntriesIn(hooksFile)
	if err != nil || len(entries) == 0 {
		t.Fatalf("terma's entries: %v (%d)", err, len(entries))
	}
	var config strings.Builder
	for _, e := range entries {
		config.WriteString("[hooks.state." + quoteTOMLString(hooksFile+":"+e.Key()) + "]\ntrusted_hash = \"" + e.Hash + "\"\n\n")
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(config.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || !trusted {
		t.Fatalf("every entry trusted: %v, %v", trusted, err)
	}
	trustedConfig := config.String()
	for _, c := range []struct {
		key  string
		want bool
	}{{"pre_tool_use:9:0", true}, {"post_tool_use:0:0", false}} {
		header := "[hooks.state." + quoteTOMLString(hooksFile+":"+c.key) + "]\n"
		disabled := trustedConfig + header + "enabled = false\n"
		if strings.Contains(trustedConfig, header) {
			disabled = strings.Replace(trustedConfig, header, header+"enabled = false\n", 1)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(disabled), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || trusted != c.want {
			t.Fatalf("%s switched off: trusted %v, want %v (%v)", c.key, trusted, c.want, err)
		}
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(trustedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	write("/usr/local/bin/terma")
	if _, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || trusted {
		t.Fatalf("rewritten hooks still trusted: %v, %v", trusted, err)
	}
}

func TestUserHooksTrustedNeedsEveryEntry(t *testing.T) {
	codexHome, hooksFile := userHooked(t)
	entries, err := termaEntriesIn(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	var config strings.Builder
	for _, e := range entries {
		config.WriteString("[hooks.state." + quoteTOMLString(hooksFile+":"+e.Key()) + "]\ntrusted_hash = \"" + e.Hash + "\"\n\n")
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(config.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc["hooks"], "PostToolUse")
	if raw, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if present, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || !present || trusted {
		t.Fatalf("no PostToolUse entry: present %v trusted %v, %v", present, trusted, err)
	}
}
