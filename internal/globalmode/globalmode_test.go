package globalmode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func sandbox(t *testing.T) (Machine, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	hooks := filepath.Join(t.TempDir(), "hooks.json")
	fake := agentstest.UserHooked{ID: "fake", Label: "fake-cli", Path: hooks}
	m := Machine{
		ConfigDir:   t.TempDir(),
		Agents:      agents.New(fake, agentstest.Agent{ID: "plain"}).Support(fake),
		Terma:       func() (string, error) { return "/opt/terma/bin/terma", nil },
		ManagedRoot: t.TempDir(),
	}
	return m, hooks
}

func TestMachineWideHooksComeAndGo(t *testing.T) {
	m, hooks := sandbox(t)
	changed, err := m.ApplyUserHooks([]string{"fake"}, true)
	if err != nil || len(changed) != 1 || changed[0] != hooks {
		t.Fatalf("ApplyUserHooks = %v, %v", changed, err)
	}
	data, _ := os.ReadFile(hooks)
	if !strings.Contains(string(data), "hook --user fake-stop") {
		t.Fatalf("hooks file:\n%s", data)
	}
	if _, err := m.ApplyUserHooks([]string{"fake"}, false); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(hooks); strings.Contains(string(data), "hook --user") {
		t.Fatalf("machine-wide hooks left:\n%s", data)
	}
}

func TestMachineWideHooksWriteThroughASymlinkedFile(t *testing.T) {
	for _, seed := range []string{`{"theme":"dark"}`, `{}`} {
		t.Run(seed, func(t *testing.T) {
			m, hooks := sandbox(t)
			target := filepath.Join(t.TempDir(), "dotfiles", "hooks.json")
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(seed), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, hooks); err != nil {
				t.Skip("symlinks unavailable:", err)
			}
			linked := func() {
				t.Helper()
				if info, err := os.Lstat(hooks); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("the link was replaced: %v", err)
				}
				if _, err := os.Stat(hooks); err != nil {
					t.Fatalf("the link dangles: %v", err)
				}
			}
			if _, err := m.ApplyUserHooks([]string{"fake"}, true); err != nil {
				t.Fatalf("ApplyUserHooks through a symlink: %v", err)
			}
			linked()
			if data, _ := os.ReadFile(target); !strings.Contains(string(data), "hook --user fake-stop") ||
				strings.Contains(seed, "dark") != strings.Contains(string(data), "dark") {
				t.Fatalf("target after install:\n%s", data)
			}
			if _, err := m.ApplyUserHooks([]string{"fake"}, false); err != nil {
				t.Fatal(err)
			}
			linked()
			if data, _ := os.ReadFile(target); strings.Contains(string(data), "hook --user") {
				t.Fatalf("target after removal:\n%s", data)
			}
		})
	}
}

func TestSetupLeavesGitsConfigurationAlone(t *testing.T) {
	m, _ := sandbox(t)
	gitconfig := filepath.Join(t.TempDir(), "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", gitconfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := os.WriteFile(gitconfig, []byte("[user]\n\tname = Dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(gitconfig)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply([]string{"fake"}, func(string) {}, func(string) {}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remove(func(string) {}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(gitconfig); string(after) != string(before) {
		t.Fatalf("git's global config changed:\n%s", after)
	}
	if entries, _ := os.ReadDir(m.ConfigDir); len(entries) > 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("setup wrote hooks into the config directory: %v", names)
	}
}

func TestUnsupportedAgentsHooksAreLeftAlone(t *testing.T) {
	m, hooks := sandbox(t)
	if _, err := m.ApplyUserHooks([]string{"fake"}, true); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(hooks)
	fake := agentstest.UserHooked{ID: "fake", Label: "fake-cli", Path: hooks}
	m.Agents = agents.New(fake)
	if changed, err := m.ApplyUserHooks(nil, false); err != nil || len(changed) != 0 {
		t.Fatalf("removal touched an unsupported agent's hooks: %v, %v", changed, err)
	}
	if after, _ := os.ReadFile(hooks); string(after) != string(before) {
		t.Fatalf("hooks file changed:\n%s", after)
	}
}

func TestMachineWideHooksInEveryFile(t *testing.T) {
	m, hooks := sandbox(t)
	other := filepath.Join(t.TempDir(), "client", "config", "hooks.json")
	kept := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(kept, []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := agentstest.UserHooked{ID: "fake", Label: "fake-cli", Path: hooks, Others: []string{other, kept}}
	m.Agents = agents.New(fake).Support(fake)

	changed, err := m.ApplyUserHooks([]string{"fake"}, true)
	if err != nil || strings.Join(changed, ",") != strings.Join([]string{hooks, other, kept}, ",") {
		t.Fatalf("ApplyUserHooks = %v, %v", changed, err)
	}
	for _, path := range []string{hooks, other, kept} {
		if data, _ := os.ReadFile(path); !strings.Contains(string(data), "hook --user fake-stop") {
			t.Fatalf("%s:\n%s", path, data)
		}
	}
	if changed, err := m.ApplyUserHooks([]string{"fake"}, false); err != nil || len(changed) != 3 {
		t.Fatalf("removal = %v, %v", changed, err)
	}
	for _, path := range []string{hooks, other, kept} {
		if data, _ := os.ReadFile(path); strings.Contains(string(data), "hook --user") {
			t.Fatalf("%s: machine-wide hooks left:\n%s", path, data)
		}
	}
	if data, _ := os.ReadFile(kept); !strings.Contains(string(data), `"theme"`) {
		t.Fatalf("the developer's setting went:\n%s", data)
	}
}

func TestMachineWideHooksReportANoteWithNoChange(t *testing.T) {
	m, hooks := sandbox(t)
	fake := agentstest.UserHooked{ID: "fake", Label: "fake-cli", Path: hooks, LeftOut: "left the file out"}
	m.Agents = agents.New(fake).Support(fake)
	var said []string
	say := func(s string) { said = append(said, s) }
	if _, err := m.Apply([]string{"fake"}, say, say, say); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(said, "fake: left the file out") {
		t.Errorf("said %q", said)
	}
	if _, err := os.Stat(hooks); !os.IsNotExist(err) {
		t.Errorf("hooks file written: %v", err)
	}
}

func TestCleanEnvHooksNameTermasDirectories(t *testing.T) {
	m, _ := sandbox(t)
	hooks := filepath.Join(t.TempDir(), "settings.json")
	m.StateDir = filepath.Join(t.TempDir(), "it's state")
	m.Getenv = func(k string) string { return map[string]string{"XDG_DATA_HOME": "/data", "PATH": "/evil"}[k] }
	clean := agentstest.CleanHooked{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "clean"}, Path: hooks}}
	m.Agents = agents.New(clean).Support(clean)
	if _, err := m.ApplyUserHooks([]string{"clean"}, true); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(hooks)
	commands := hookCommands(t, data)
	want := "TERMA_CONFIG_DIR='" + m.ConfigDir + "' TERMA_STATE_DIR='" + strings.ReplaceAll(m.StateDir, "'", `'\''`) + "' XDG_DATA_HOME='/data' '/opt/terma/bin/terma' hook --user clean-stop"
	if !slices.ContainsFunc(commands, func(c string) bool { return strings.Contains(c, want) }) || strings.Contains(string(data), "PATH=") {
		t.Fatalf("hook commands %q, want %s", commands, want)
	}
	if changed, err := m.ApplyUserHooks([]string{"clean"}, true); err != nil || len(changed) != 0 {
		t.Fatalf("reinstall changed %v, %v", changed, err)
	}
	if _, err := m.ApplyUserHooks([]string{"clean"}, false); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(hooks); strings.Contains(string(data), "hook --user") {
		t.Fatalf("machine-wide hooks left:\n%s", data)
	}
}

func TestSetupRewritesHooksPinnedToAnotherEnvironment(t *testing.T) {
	m, _ := sandbox(t)
	hooks := filepath.Join(t.TempDir(), "settings.json")
	clean := agentstest.CleanHooked{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "clean"}, Path: hooks}}
	m.Agents = agents.New(clean).Support(clean)
	m.Getenv = func(k string) string { return map[string]string{"TERMA_ENV": "dev"}[k] }
	if _, err := m.ApplyUserHooks([]string{"clean"}, true); err != nil {
		t.Fatal(err)
	}
	m.Getenv = func(string) string { return "" }
	if _, err := m.ApplyUserHooks([]string{"clean"}, true); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(hooks); strings.Contains(string(data), "TERMA_ENV") {
		t.Fatalf("setup kept another environment's hooks:\n%s", data)
	}
}

func hookCommands(t *testing.T, data []byte) []string {
	t.Helper()
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("hooks file %s: %v", data, err)
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if s, ok := e.(string); ok && k == "command" {
					out = append(out, s)
					continue
				}
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(doc)
	return out
}

type managedFakeAgent struct {
	agentstest.UserHooked
	rel string
}

func (f managedFakeAgent) ManagedHookFiles(root string) []string {
	return []string{filepath.Join(root, f.rel)}
}

func (f managedFakeAgent) ManagedConfig(func(string) string) (string, []byte, error) {
	return "", nil, nil
}

func (f managedFakeAgent) ManagedDeploy() string { return "" }

func TestManagedDeployedUsesStructuredInspection(t *testing.T) {
	m, hooks := sandbox(t)
	home := os.Getenv("HOME")
	managed := managedFakeAgent{
		UserHooked: agentstest.UserHooked{ID: "managed", Label: "managed-cli", Path: hooks},
		rel:        filepath.Join("etc", "managed.json"),
	}
	m.Agents = agents.New(managed).Support(managed)

	managedPath := filepath.Join(m.ManagedRoot, managed.rel)
	if err := os.MkdirAll(filepath.Dir(managedPath), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(managedPath, []byte("// \"command\": \"terma hook --user stop\"\n{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.ManagedDeployed("managed") {
		t.Fatal("ManagedDeployed returned true for commented-out managed hook")
	}

	homeCmd := hookmgr.ManagedHookCommand("$HOME/.local/bin/terma")("stop")
	activePayload, err := json.Marshal(map[string]any{
		"hooks": map[string]any{
			"Stop": []any{
				map[string]any{"hooks": []any{map[string]any{"type": "command", "command": homeCmd}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedPath, activePayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if m.ManagedDeployed("managed") {
		t.Fatal("ManagedDeployed returned true when $HOME/.local/bin/terma does not exist")
	}

	homeBin := filepath.Join(home, ".local", "bin", "terma")
	if err := os.MkdirAll(filepath.Dir(homeBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(homeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !m.ManagedDeployed("managed") {
		t.Fatal("ManagedDeployed returned false for active runnable managed hook")
	}

	if err := os.WriteFile(managedPath, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.ManagedDeployed("managed") {
		t.Fatal("ManagedDeployed returned true for disableAllHooks=true")
	}

	if err := os.WriteFile(managedPath, []byte(`{"allowManagedHooksOnly":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.ManagedDeployed("managed") {
		t.Fatal("ManagedDeployed returned true for allowManagedHooksOnly=true without active hooks")
	}
}
