package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type pluginPath struct{ agent, path, older string }

func pluginPaths(t *testing.T) []pluginPath {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, "agent"))
	return []pluginPath{
		{"opencode", filepath.Join(home, "xdg", "opencode", "plugins", "terma.js"), "// Terma telemetry plugin for OpenCode.\n// an earlier release\n"},
		{"pi", filepath.Join(home, "agent", "extensions", "terma.ts"), "// Terma extension for Pi (@earendil-works/pi-coding-agent).\n// an earlier release\n"},
		{"omp", filepath.Join(home, "agent", "extensions", "terma-omp.ts"), "// Terma extension for OMP.\n// an earlier release\n"},
	}
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSetupAndTeardownKeepTheUsersOwnPlugin(t *testing.T) {
	const mine = "// my own plugin\n"
	for i, agent := range []string{"opencode", "pi", "omp"} {
		for _, kind := range []string{"file", "folder"} {
			t.Run(agent+" "+kind, func(t *testing.T) {
				setupMachine(t, newFakeAuth(t))
				p := pluginPaths(t)[i]
				kept := p.path
				if kind == "folder" {
					kept = filepath.Join(p.path, "index.ts")
				}
				put(t, kept, mine)
				intact := func(after, out string) {
					t.Helper()
					if data, err := os.ReadFile(kept); err != nil || string(data) != mine {
						t.Fatalf("%s changed the user's own %s (%q, %v):\n%s", after, kept, data, err, out)
					}
				}
				out, err := runTerma(t, "setup", "--harness", agent+",codex")
				if err != nil {
					t.Fatalf("setup: %v\n%s", err, out)
				}
				intact("setup", out)
				if !strings.Contains(out, filepath.Base(p.path)) || !strings.Contains(out, "Move or rename it") {
					t.Errorf("setup did not say what it left:\n%s", out)
				}
				if data, _ := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")); !strings.Contains(string(data), "127.0.0.1") {
					t.Errorf("setup stopped before the next agent:\n%s", out)
				}
				if out, err = runTerma(t, "teardown", "--yes"); err != nil {
					t.Fatalf("teardown: %v\n%s", err, out)
				}
				intact("teardown", out)
			})
		}
	}
}

func TestSetupAndTeardownReplaceAnEarlierReleasesPlugin(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	paths := pluginPaths(t)
	for _, p := range paths {
		put(t, p.path, p.older)
	}
	if out, err := runTerma(t, "setup", "--harness", "opencode,pi,omp"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	for _, p := range paths {
		if data, _ := os.ReadFile(p.path); !strings.Contains(string(data), "hookCommand") || string(data) == p.older {
			t.Errorf("setup did not replace %s", p.path)
		}
		put(t, p.path, p.older)
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	for _, p := range paths {
		if _, err := os.Stat(p.path); !os.IsNotExist(err) {
			t.Errorf("teardown left terma's own %s: %v", p.path, err)
		}
	}
}
