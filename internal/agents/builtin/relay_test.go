package builtin

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

// Targets keep the selection's order once each, and drop a name that exports nothing.
func TestTargetsDropNonExportersAndPreserveOrder(t *testing.T) {
	t.Parallel()
	got := reg.RelayTargets([]string{"claude", "codex", "cursor", "pi", "pi", "unknown"})
	want := []string{"claude", "codex", "pi"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	if reg.NameForTool("claude-code") != "claude" || reg.NameForTool("codex") != "codex" || reg.NameForTool("cursor") != "cursor" {
		t.Fatal("hook labels lost their key identity")
	}
	if _, ok := reg.Find[agents.RelayExporter]("cursor"); ok {
		t.Fatal("a hooks-only agent was accepted as an exporter")
	}
}

// Configuring one agent neither overwrites another's files nor puts the relay's
// credentials in the environment tools inherit.
func TestConfigureIsolatesAgentFilesAndEnvironment(t *testing.T) {
	for _, a := range reg.With[agents.RelayExporter]() {
		t.Run(a.Name(), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("PATH", "") // Hermes activation becomes a developer action.
			e, _ := Agents(filepath.Join(home, "terma")).Find[agents.RelayExporter](a.Name())
			for key, dir := range map[string]string{
				"CLAUDE_CONFIG_DIR": "claude", "CODEX_HOME": "codex", "XDG_CONFIG_HOME": "xdg",
				"PI_CODING_AGENT_DIR": "pi", "HERMES_HOME": "hermes",
				"GEMINI_CLI_HOME": "gemini", "DSH_HOME": "dsh", "COPILOT_HOME": "copilot",
			} {
				t.Setenv(key, filepath.Join(home, dir))
			}
			paths := map[string]string{
				"claude": "claude/settings.json", "codex": "codex/config.toml",
				"opencode": "xdg/opencode/plugins/terma.js", "omp": "pi/.env",
				"pi": "pi/extensions/terma.ts", "hermes": "hermes/plugins/terma/__init__.py",
				"gemini": "gemini/.gemini/settings.json", "dsh": "dsh/plugins/terma-relay.mjs",
				"copilot": vscodeSettings(t, home),
			}
			if _, ok := paths[e.Name()]; !ok {
				t.Fatalf("this test knows no configuration file for %s", e.Name())
			}
			for name, path := range paths {
				if name == e.Name() {
					continue
				}
				full := filepath.Join(home, path)
				if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte("other agent's configuration"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := os.Environ()
			state := filepath.Join(home, "state")
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			result, err := e.ConfigureRelay(t.Context(), agents.RelayConfig{Endpoint: "http://127.0.0.1:43180", Token: "0123456789abcdef0123456789abcdef0123456789abcdef", HookCommand: []string{"/usr/local/bin/terma", "hook"}})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, os.Environ()) {
				t.Fatal("configuration changed the tool environment")
			}
			for name, path := range paths {
				body, err := os.ReadFile(filepath.Join(home, path))
				if err != nil {
					t.Fatal(err)
				}
				if name != e.Name() && string(body) != "other agent's configuration" {
					t.Errorf("overwrote %s's configuration", name)
				}
				if name == e.Name() && !strings.Contains(string(body), "0123456789abcdef0123456789abcdef0123456789abcdef") {
					t.Error("the selected exporter lacks its local credential")
				}
			}
			if strings.Contains(strings.Join(result.Notes, " "), "0123456789abcdef0123456789abcdef0123456789abcdef") {
				t.Fatal("a configuration note exposed the local credential")
			}
			for _, p := range result.Paths {
				if rel, err := filepath.Rel(home, p); err != nil || strings.HasPrefix(rel, "..") {
					t.Errorf("wrote %s, outside the developer's home", p)
					continue
				}
				if body, _ := os.ReadFile(p); strings.Contains(string(body), "0123456789abcdef0123456789abcdef0123456789abcdef") {
					if info, _ := os.Stat(p); info.Mode().Perm()&0o077 != 0 {
						t.Errorf("%s holds the relay's token and is %v", p, info.Mode().Perm())
					}
				}
			}
			if pointed, known := e.RelayPointed("127.0.0.1:43180"); known && !pointed {
				t.Error("the exporter it just configured does not read as pointed at the relay")
			}
			if e.Name() == "hermes" && (!result.Pending || len(result.Notes) == 0) {
				t.Fatal("failed activation was reported as ready")
			}
		})
	}
}

// vscodeSettings is the user settings file, relative to home, of a VS Code Copilot has run
// in, in the sandbox: an editor it never ran in gets no settings.
func vscodeSettings(t *testing.T, home string) string {
	t.Helper()
	base := filepath.Join(home, "vscode")
	t.Setenv("VSCODE_APPDATA", base)
	// No exporter of the developer's own in the shell the tests run from: VS Code would
	// read it ahead of its settings, and setup then writes none.
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	user := filepath.Join(base, "Code", "User")
	if err := os.MkdirAll(filepath.Join(user, "globalStorage", "github.copilot-chat"), 0o700); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(home, filepath.Join(user, "settings.json"))
	if err != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("VS Code's settings are outside the sandbox: %s, %v", user, err)
	}
	return filepath.ToSlash(rel)
}

// tokens are two setups' relay tokens, in the form setup generates.
var tokens = map[string]string{"first": strings.Repeat("0123456789abcdef", 3), "later": strings.Repeat("fedcba9876543210", 3)}

// Undoing a setup leaves every file it cannot prove is its own as it was, and names none's
// token: a later setup's that shares the home, and its own once its token is lost or damaged.
func TestUnconfigureRelayLeavesWhatItCannotProve(t *testing.T) {
	for _, a := range reg.With[agents.RelayExporter]() {
		for _, tc := range []struct {
			name, token string
			setups      []string
		}{
			{"a later setup's", tokens["first"], []string{"first", "later"}},
			{"a later setup's, with no token", "", []string{"first", "later"}},
			{"a later setup's, with a one-character token", "e", []string{"first", "later"}},
			{"its own, with no token", "", []string{"first"}},
			{"its own, with a one-character token", "0", []string{"first"}},
			{"its own, with a cut token", tokens["first"][:47], []string{"first"}},
			{"its own, with a longer token", tokens["first"] + "0", []string{"first"}},
		} {
			t.Run(a.Name()+"/"+tc.name, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("SHELL", "/bin/sh")
				t.Setenv("PATH", "")
				for key, dir := range map[string]string{
					"CLAUDE_CONFIG_DIR": "claude", "CODEX_HOME": "codex", "XDG_CONFIG_HOME": "xdg",
					"PI_CODING_AGENT_DIR": "pi", "HERMES_HOME": "hermes",
					"GEMINI_CLI_HOME": "gemini", "DSH_HOME": "dsh", "COPILOT_HOME": "copilot",
				} {
					t.Setenv(key, filepath.Join(home, dir))
				}
				vscodeSettings(t, home)
				var first agents.RelayExporter
				for _, setup := range tc.setups {
					e, _ := Agents(filepath.Join(t.TempDir(), setup)).Find[agents.RelayExporter](a.Name())
					if first == nil {
						first = e
					}
					if _, err := e.ConfigureRelay(t.Context(), agents.RelayConfig{Endpoint: "http://127.0.0.1:43180",
						Token: tokens[setup], HookCommand: []string{"terma", "hook"}}); err != nil {
						t.Fatal(err)
					}
				}
				files := func() map[string]string {
					found := map[string]string{}
					_ = filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
						if err == nil && !d.IsDir() {
							data, _ := os.ReadFile(path)
							found[strings.TrimPrefix(path, home)] = string(data)
						}
						return err
					})
					return found
				}
				before := files()
				result, err := first.UnconfigureRelay(t.Context(), tc.token)
				if err != nil {
					t.Fatal(err)
				}
				if after := files(); !reflect.DeepEqual(before, after) {
					t.Errorf("files changed from %v\nto %v", before, after)
				}
				notes := strings.Join(result.Notes, "\n")
				if !result.Left || len(result.Paths) > 0 || !strings.Contains(notes, "it does not hold this setup's relay token. If terma wrote it, ") {
					t.Errorf("result does not say what stayed and how to undo it: %+v", result)
				}
				for setup, token := range tokens {
					if strings.Contains(notes, token) {
						t.Errorf("a note holds the %s setup's token: %s", setup, notes)
					}
				}
			})
		}
	}
}

// Unconfiguring leaves none of the relay's token in an agent's files, and again has nothing to undo.
func TestUnconfigureRelayUndoesConfigure(t *testing.T) {
	for _, a := range reg.With[agents.RelayExporter]() {
		t.Run(a.Name(), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("PATH", "") // no Hermes to enable or disable the plugin
			for key, dir := range map[string]string{
				"CLAUDE_CONFIG_DIR": "claude", "CODEX_HOME": "codex", "XDG_CONFIG_HOME": "xdg",
				"PI_CODING_AGENT_DIR": "pi", "HERMES_HOME": "hermes",
				"GEMINI_CLI_HOME": "gemini", "DSH_HOME": "dsh", "COPILOT_HOME": "copilot",
			} {
				t.Setenv(key, filepath.Join(home, dir))
			}
			e, _ := Agents(filepath.Join(home, "terma")).Find[agents.RelayExporter](a.Name())
			vscodeSettings(t, home)
			const token = "0123456789abcdef0123456789abcdef0123456789abcdef"
			cfg := agents.RelayConfig{Endpoint: "http://127.0.0.1:43180", Token: token, HookCommand: []string{"terma", "hook"}}
			if _, err := e.ConfigureRelay(t.Context(), cfg); err != nil {
				t.Fatal(err)
			}
			holding := func() []string {
				var found []string
				_ = filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return err
					}
					if data, _ := os.ReadFile(path); strings.Contains(string(data), token) {
						found = append(found, strings.TrimPrefix(path, home))
					}
					return nil
				})
				return found
			}
			if len(holding()) == 0 {
				t.Fatal("configure wrote the token nowhere; the test cannot tell an undo")
			}
			undone, err := e.UnconfigureRelay(t.Context(), token)
			if err != nil || len(undone.Paths) == 0 {
				t.Fatalf("unconfigure: %+v, %v", undone, err)
			}
			if left := holding(); len(left) > 0 {
				t.Fatalf("the relay's token is still in %v", left)
			}
			if again, err := e.UnconfigureRelay(t.Context(), token); err != nil || len(again.Paths) > 0 {
				t.Fatalf("a second unconfigure changed %v, %v", again.Paths, err)
			}
		})
	}
}
