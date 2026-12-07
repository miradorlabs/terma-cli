package contract

import (
	"bytes"
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

var update = flag.Bool("update", false, "rewrite the snapshots from the current build")

const terma = "/usr/local/bin/terma"

func TestUserHookFiles(t *testing.T) {
	t.Parallel()
	for _, a := range builtin.Agents("").With[agents.UserHooks]() {
		t.Run(a.Name(), func(t *testing.T) {
			if runtime.GOOS == "windows" && a.Name() == "codex" {
				t.Skip("the snapshot is the file written off Windows; codex's own tests pin its Windows form")
			}
			dir := t.TempDir()
			plan, err := a.PlanUserHooks(dir, hookmgr.UserHookCommand(terma), true)
			if err != nil {
				t.Fatal(err)
			}
			files := map[string][]byte{}
			for _, c := range plan.Changes {
				files[c.Path] = c.After
			}
			check(t, filepath.Join("user", a.Name()), files, dir)
		})
	}
}

func TestManagedConfiguration(t *testing.T) {
	t.Parallel()
	command := hookmgr.ManagedHookCommand("$HOME/.local/bin/terma")
	files := map[string][]byte{}
	for _, a := range builtin.Agents("").With[agents.ManagedHooks]() {
		name, data, err := a.ManagedConfig(command)
		if err != nil {
			t.Fatal(err)
		}
		files[a.Name()+"/"+name] = data
	}
	check(t, "managed", files, "")
}

func TestRelayExporterFiles(t *testing.T) {
	for _, a := range builtin.Agents("").With[agents.RelayExporter]() {
		t.Run(a.Name(), func(t *testing.T) {
			if runtime.GOOS == "windows" && a.Name() == "claude" {
				t.Skip("the snapshot is the otelHeadersHelper written off Windows; Windows keeps the inline header")
			}
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("PATH", "")
			e, _ := builtin.Agents(filepath.Join(home, ".terma-state")).Find[agents.RelayExporter](a.Name())
			for key, dir := range map[string]string{
				"CLAUDE_CONFIG_DIR": "claude", "CODEX_HOME": "codex", "XDG_CONFIG_HOME": "xdg",
				"PI_CODING_AGENT_DIR": "pi", "HERMES_HOME": "hermes",
				"GEMINI_CLI_HOME": "gemini", "DSH_HOME": "dsh", "COPILOT_HOME": "copilot", "VSCODE_APPDATA": "vscode",
			} {
				t.Setenv(key, filepath.Join(home, dir))
			}
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
			if err := os.MkdirAll(filepath.Join(home, "vscode", "Code", "User", "globalStorage", "github.copilot-chat"), 0o700); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(home, ".terma-state", "relay")
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			_, err := e.ConfigureRelay(t.Context(), agents.RelayConfig{
				Endpoint: "http://127.0.0.1:43180", Token: "relay-token",
				HookCommand: []string{terma, "hook"},
			})
			if err != nil {
				t.Fatal(err)
			}
			files := map[string][]byte{}
			err = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				rel, _ := filepath.Rel(home, path)
				if d.IsDir() {
					if rel == ".terma-state" {
						return filepath.SkipDir
					}
					return nil
				}
				body, err := os.ReadFile(path)
				files[filepath.ToSlash(rel)] = body
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			check(t, filepath.Join("relay", e.Name()), files, home)
		})
	}
}

func check(t *testing.T, dir string, files map[string][]byte, root string) {
	t.Helper()
	if len(files) == 0 {
		t.Fatal("nothing was written")
	}
	want := filepath.Join("testdata", dir)
	if *update {
		if err := os.RemoveAll(want); err != nil {
			t.Fatal(err)
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		got := files[name]
		if root != "" {
			got = bytes.ReplaceAll(got, []byte(root), []byte("$ROOT"))
		}
		path := filepath.Join(want, filepath.FromSlash(name))
		if *update {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: no snapshot (%v); a new file is a release decision: accept it with -update", name, err)
			continue
		}
		if !bytes.Equal(body, got) {
			t.Errorf("%s changed:\n--- snapshot\n%s\n--- now\n%s", name, body, got)
		}
	}
	if *update {
		return
	}
	_ = filepath.WalkDir(want, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(want, path)
		if _, ok := files[filepath.ToSlash(rel)]; !ok && !strings.HasPrefix(filepath.Base(rel), ".") {
			t.Errorf("%s is no longer written", filepath.ToSlash(rel))
		}
		return nil
	})
}

func TestAllPlannedHooksAreGuardedOneLiners(t *testing.T) {
	t.Parallel()
	checkCommands := func(t *testing.T, label, path string, data []byte) {
		t.Helper()
		var parsed any
		switch {
		case strings.HasSuffix(path, ".json"):
			if err := json.Unmarshal(data, &parsed); err != nil {
				t.Fatalf("%s (%s): parse json: %v", label, path, err)
			}
		case strings.HasSuffix(path, ".toml"):
			if err := toml.Unmarshal(data, &parsed); err != nil {
				t.Fatalf("%s (%s): parse toml: %v", label, path, err)
			}
		default:
			t.Fatalf("%s (%s): unexpected hook file format", label, path)
		}
		var cmds []string
		collectHookCommands(parsed, &cmds)
		if len(cmds) == 0 {
			t.Fatalf("%s (%s): found no hook command entries", label, path)
		}
		for _, cmd := range cmds {
			if strings.ContainsAny(cmd, "\r\n") {
				t.Errorf("%s (%s): multiline hook command %q; hook entries must stay dumb one-liners", label, path, cmd)
			}
			if !hookmgr.IsOwnedHookCommand(cmd) {
				t.Errorf("%s (%s): hook command %q is not a guarded `terma hook` one-liner", label, path, cmd)
			}
		}
	}

	for _, a := range builtin.Agents("").With[agents.UserHooks]() {
		t.Run("user/"+a.Name(), func(t *testing.T) {
			if runtime.GOOS == "windows" && a.Name() == "codex" {
				t.Skip("Windows codex hook commands are validated by hookmgr WindowsHookCommand tests")
			}
			plan, err := a.PlanUserHooks(t.TempDir(), hookmgr.UserHookCommand(terma), true)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range plan.Changes {
				checkCommands(t, "user/"+a.Name(), c.Path, c.After)
			}
		})
	}
	managedCmd := hookmgr.ManagedHookCommand("$HOME/.local/bin/terma")
	for _, a := range builtin.Agents("").With[agents.ManagedHooks]() {
		t.Run("managed/"+a.Name(), func(t *testing.T) {
			name, data, err := a.ManagedConfig(managedCmd)
			if err != nil {
				t.Fatal(err)
			}
			checkCommands(t, "managed/"+a.Name(), name, data)
		})
	}
}

func collectHookCommands(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if k == "command" {
				if s, ok := val.(string); ok {
					*out = append(*out, s)
					continue
				}
			}
			collectHookCommands(val, out)
		}
	case []any:
		for _, item := range x {
			collectHookCommands(item, out)
		}
	}
}
