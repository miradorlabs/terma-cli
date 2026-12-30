package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func setUpWithCodexHome(t *testing.T) (codexConfig, mine string) {
	t.Helper()
	setupMachine(t, newFakeAuth(t))
	cx := t.TempDir()
	codexConfig, mine = filepath.Join(cx, "config.toml"), "model = \"gpt-5\"\n"
	if err := os.WriteFile(codexConfig, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", cx)
	if out, err := runTerma(t, "setup", "--harness", "codex,claude"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); !strings.Contains(string(data), "127.0.0.1") {
		t.Fatalf("setup did not point Codex at the relay:\n%s", data)
	}
	if data, _ := os.ReadFile(filepath.Join(cx, "hooks.json")); !strings.Contains(string(data), "codex-") {
		t.Fatalf("setup wrote no Codex hooks:\n%s", data)
	}
	return codexConfig, mine
}

func TestTeardownRestoresAFolderOnlySetupKnew(t *testing.T) {
	codexConfig, mine := setUpWithCodexHome(t)
	other := t.TempDir()
	t.Setenv("CODEX_HOME", other)
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); string(data) != mine {
		t.Errorf("Codex's config was not restored:\n%s\n%s", data, out)
	}
	if data, _ := os.ReadFile(filepath.Join(filepath.Dir(codexConfig), "hooks.json")); strings.Contains(string(data), "terma") {
		t.Errorf("Codex's hooks still call terma:\n%s", data)
	}
	if got := os.Getenv("CODEX_HOME"); got != other {
		t.Errorf("teardown left CODEX_HOME=%q", got)
	}
	if _, err := os.Stat(filepath.Join(testApp.dir, config.SetupDir)); !os.IsNotExist(err) {
		t.Errorf("teardown left its setup folder: %v", err)
	}
}

func TestTeardownNamesAFolderAnOlderSetupDidNotRecord(t *testing.T) {
	for name, damage := range map[string]func(path string) error{
		"no record":      os.Remove,
		"damaged record": func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			codexConfig, mine := setUpWithCodexHome(t)
			if err := damage(testApp.agentHomesPath()); err != nil {
				t.Fatal(err)
			}
			cx := os.Getenv("CODEX_HOME")
			t.Setenv("CODEX_HOME", t.TempDir())
			out, err := runTerma(t, "teardown", "--yes")
			if err != nil {
				t.Fatalf("teardown: %v\n%s", err, out)
			}
			if !strings.Contains(out, codexConfig) || !strings.Contains(out, "with CODEX_HOME set") {
				t.Fatalf("teardown did not name %s:\n%s", codexConfig, out)
			}
			t.Setenv("CODEX_HOME", cx)
			if out, err := runTerma(t, "teardown", "--yes"); err != nil {
				t.Fatalf("second teardown: %v\n%s", err, out)
			}
			if data, _ := os.ReadFile(codexConfig); string(data) != mine {
				t.Errorf("following the advice did not restore Codex:\n%s", data)
			}
		})
	}
}

func TestEveryRecordedFolderIsRestored(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	root := t.TempDir()
	set := func(name string) {
		t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(root, name, "pi"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, name, "xdg"))
		t.Setenv("GROK_HOME", filepath.Join(root, name, "grok"))
		t.Setenv("COPILOT_HOME", filepath.Join(root, name, "copilot"))
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, name, "claude"))
	}
	t.Setenv("PATH", t.TempDir())
	set("one")
	if out, err := runTerma(t, "setup", "--harness", "claude,opencode,pi,copilot,grok,muse"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	naming := func() (left []string) {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if data, _ := os.ReadFile(path); strings.Contains(string(data), "hook") {
					left = append(left, path)
				}
			}
			return nil
		})
		return left
	}
	if got := naming(); len(got) < 5 {
		t.Fatalf("setup wrote only %v", got)
	}
	set("two")
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if left := naming(); len(left) > 0 {
		t.Errorf("teardown left terma in %v", left)
	}
}
