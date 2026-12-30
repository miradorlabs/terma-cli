package doctor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

type versioned struct {
	agentstest.UserHooked
	version string
}

func (v versioned) DetectedVersion(context.Context) string { return v.version }

func binary(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAgentHooksCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	fake := versioned{agentstest.UserHooked{ID: "fake", Path: path}, "1.5.15"}
	reg := agents.New(fake).Support(fake)
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	install := func(terma string) {
		t.Helper()
		plan, err := fake.PlanUserHooks(dir, hookmgr.UserHookCommand(terma), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(dir, plan); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want Status, contains string) {
		t.Helper()
		c, ok := AgentHooksCheck(ctx, reg, []string{"fake"}, exe)
		if !ok || c.Status != want || !strings.Contains(c.Detail, contains) {
			t.Fatalf("check = %+v, %v; want %v naming %q", c, ok, want, contains)
		}
	}

	if _, ok := AgentHooksCheck(ctx, reg, nil, exe); ok {
		t.Error("an agent the developer did not choose was checked")
	}
	if c, ok := AgentHooksCheck(ctx, reg, []string{"fake"}, ""); !ok || c.Status != Warn {
		t.Errorf("unknown terma: %+v, %v; want a warning, never silence", c, ok)
	}
	if _, ok := AgentHooksCheck(ctx, agents.New(fake), []string{"fake"}, exe); ok {
		t.Error("an agent this build does not offer was checked")
	}

	check(Fail, "fake 1.5.15")
	install(exe)
	check(Pass, "fake 1.5.15")

	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "terma")
		if err := os.Symlink(exe, link); err != nil {
			t.Fatal(err)
		}
		install(link)
		check(Pass, "fake")
	}

	other := binary(t, filepath.Join(t.TempDir(), "other", "terma"))
	install(other)
	check(Warn, "other")

	install(filepath.Join(t.TempDir(), "gone", "terma"))
	check(Fail, "out of date")

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(Fail, "hooks.json")
}

func TestAgentHooksCheckEveryFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, client := t.TempDir(), t.TempDir()
	path, other := filepath.Join(dir, "hooks.json"), filepath.Join(client, "hooks.json")
	fake := agentstest.UserHooked{ID: "fake", Path: path, Others: []string{other}}
	reg := agents.New(fake).Support(fake)
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	install := func(dir string) {
		t.Helper()
		plan, err := fake.PlanUserHooks(dir, hookmgr.UserHookCommand(exe), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(dir, plan); err != nil {
			t.Fatal(err)
		}
	}
	install(dir)
	c, ok := AgentHooksCheck(ctx, reg, []string{"fake"}, exe)
	if !ok || c.Status != Fail || !strings.Contains(c.Detail, output.TildePath(other)) || strings.Contains(c.Detail, output.TildePath(path)) {
		t.Fatalf("one file without the hooks: %+v, %v", c, ok)
	}
	install(client)
	if c, ok := AgentHooksCheck(ctx, reg, []string{"fake"}, exe); !ok || c.Status != Pass {
		t.Fatalf("every file with the hooks: %+v, %v", c, ok)
	}
}

func TestAgentHooksCheckForACleanEnvironmentAgent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	clean := agentstest.CleanHooked{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "clean"}, Path: path}}
	reg := agents.New(clean).Support(clean)
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	env := map[string]string{"TERMA_CONFIG_DIR": "/c", "TERMA_STATE_DIR": "/s"}
	install := func(terma string, env map[string]string) {
		t.Helper()
		plan, err := clean.PlanUserHooks(dir, hookmgr.UserHookCommandIn(terma, env), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(dir, plan); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		terma  string
		env    map[string]string
		status Status
	}{
		{"this terma", exe, env, Pass},
		{"another terma", binary(t, filepath.Join(t.TempDir(), "other", "terma")), env, Warn},
		{"other directories", exe, map[string]string{"TERMA_CONFIG_DIR": "/elsewhere"}, Fail},
	} {
		install(tc.terma, tc.env)
		if c, ok := AgentHooksCheckIn(ctx, reg, []string{"clean"}, exe, env); !ok || c.Status != tc.status {
			t.Errorf("%s: %+v", tc.name, c)
		}
	}
}

func TestAgentHooksCheckFlagsHooksGivenAnotherEnvironment(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	clean := agentstest.CleanHooked{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "clean"}, Path: path}}
	reg := agents.New(clean).Support(clean)
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	plan, err := clean.PlanUserHooks(dir, hookmgr.UserHookCommandIn(exe, map[string]string{"TERMA_ENV": "dev"}), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(dir, plan); err != nil {
		t.Fatal(err)
	}
	if c, ok := AgentHooksCheckIn(ctx, reg, []string{"clean"}, exe, map[string]string{}); !ok || c.Status != Fail {
		t.Fatalf("hooks pinned to another environment passed: %+v", c)
	}
}

type fakeRelayOnlyAgent struct {
	agentstest.Agent
	pointed bool
}

func (f fakeRelayOnlyAgent) ConfigureRelay(context.Context, agents.RelayConfig) (agents.RelayResult, error) {
	return agents.RelayResult{}, nil
}

func (f fakeRelayOnlyAgent) UnconfigureRelay(context.Context, string) (agents.RelayResult, error) {
	return agents.RelayResult{}, nil
}

func (f fakeRelayOnlyAgent) RelayPointed(string) (bool, bool) { return f.pointed, true }

type fakeRelayAndHooks struct {
	agentstest.UserHooked
	pointed bool
}

func (f fakeRelayAndHooks) ConfigureRelay(context.Context, agents.RelayConfig) (agents.RelayResult, error) {
	return agents.RelayResult{}, nil
}

func (f fakeRelayAndHooks) UnconfigureRelay(context.Context, string) (agents.RelayResult, error) {
	return agents.RelayResult{}, nil
}

func (f fakeRelayAndHooks) RelayPointed(string) (bool, bool) { return f.pointed, true }

type fakePluginAgent struct {
	agentstest.Agent
	installed  bool
	token      string
	tokenKnown bool
}

func (f fakePluginAgent) HookPluginInstalled() bool { return f.installed }

func (f fakePluginAgent) RelayTokenCurrent(token string) (bool, bool) {
	if !f.tokenKnown {
		return false, false
	}
	return f.token == token, true
}

type fakeManagedAgent struct {
	agentstest.UserHooked
	managedRel string
}

func (f fakeManagedAgent) ManagedHookFiles(root string) []string {
	return []string{filepath.Join(root, f.managedRel)}
}

func (fakeManagedAgent) ManagedConfig(func(string) string) (string, []byte, error) {
	return "", nil, nil
}

func (fakeManagedAgent) ManagedDeploy() string { return "" }

type fakeStaticHookAgent struct {
	agentstest.UserHooked
	planCalled *bool
}

func (f fakeStaticHookAgent) PlanUserHooks(string, func(string) string, bool) (hookmgr.Plan, error) {
	if f.planCalled != nil {
		*f.planCalled = true
	}
	return hookmgr.Plan{}, os.ErrPermission
}

func (f fakeStaticHookAgent) PlanUserHooksStatic(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	return f.UserHooked.PlanUserHooks(dir, command, install)
}

type fakeStaticPathsAgent struct {
	agentstest.UserHooked
	staticPaths []string
}

func (f fakeStaticPathsAgent) StaticUserHooksPaths() ([]string, error) {
	return f.staticPaths, nil
}

type fakeTrustedHookAgent struct {
	agentstest.UserHooked
	present bool
	trusted bool
	err     error
}

func (f fakeTrustedHookAgent) UserHooksTrustStep() string { return "approve hooks" }

func (fakeTrustedHookAgent) UserHooksAwaitApproval(func(string) string) (bool, error) {
	return false, nil
}

func (f fakeTrustedHookAgent) UserHooksTrusted() (bool, bool, error) {
	return f.present, f.trusted, f.err
}

type fakeManagedTrustedAgent struct {
	fakeManagedAgent
	present bool
	trusted bool
}

func (f fakeManagedTrustedAgent) UserHooksTrustStep() string { return "approve hooks" }

func (fakeManagedTrustedAgent) UserHooksAwaitApproval(func(string) string) (bool, error) {
	return false, nil
}

func (f fakeManagedTrustedAgent) UserHooksTrusted() (bool, bool, error) {
	return f.present, f.trusted, nil
}

func TestAgentConnected(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	opts := AgentConnectedOptions{Exe: exe}

	if AgentConnected(agentstest.Agent{ID: "plain"}, opts) {
		t.Error("plain agent reported connected")
	}
	if AgentConnected(fakeRelayOnlyAgent{Agent: agentstest.Agent{ID: "relay-only"}, pointed: true}, opts) {
		t.Error("relay-only agent without hooks or plugin reported connected")
	}

	dir := t.TempDir()
	hooked := agentstest.UserHooked{Agent: agentstest.Agent{ID: "h1"}, Path: filepath.Join(dir, "hooks.json")}
	if AgentConnected(fakeRelayAndHooks{UserHooked: hooked, pointed: true}, opts) {
		t.Error("user-hooks agent with relay pointed but zero hooks reported connected")
	}
	plan, err := hooked.PlanUserHooks(dir, hookmgr.UserHookCommand(exe), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(dir, plan); err != nil {
		t.Fatal(err)
	}
	if !AgentConnected(hooked, opts) {
		t.Error("installed user-hooks agent reported not connected")
	}
	if !AgentConnected(fakeRelayAndHooks{UserHooked: hooked, pointed: false}, opts) {
		t.Error("user-hooks agent with intact hooks was hidden by negative relay verdict")
	}
	if !AgentConnected(hooked, AgentConnectedOptions{}) {
		t.Error("installed user-hooks agent referencing runnable terma binary reported not connected with empty exe")
	}

	planCalled := false
	staticAgent := fakeStaticHookAgent{UserHooked: hooked, planCalled: &planCalled}
	if !AgentConnected(staticAgent, opts) {
		t.Error("static user-hooks agent reported not connected")
	}
	if planCalled {
		t.Error("AgentConnected called PlanUserHooks instead of PlanUserHooksStatic")
	}

	multiHooked := agentstest.UserHooked{
		Agent:  agentstest.Agent{ID: "h1"},
		Path:   filepath.Join(t.TempDir(), "hooks.json"),
		Others: []string{hooked.Path},
	}
	if AgentConnected(multiHooked, opts) {
		t.Error("multi-path agent with missing default path reported connected without StaticUserHooksFiles")
	}
	if !AgentConnected(fakeStaticPathsAgent{UserHooked: multiHooked, staticPaths: []string{hooked.Path}}, opts) {
		t.Error("StaticUserHooksFiles agent with installed client path reported not connected")
	}

	if AgentConnected(fakeTrustedHookAgent{UserHooked: hooked, present: true, trusted: false}, opts) {
		t.Error("unapproved/disabled user-hooks agent reported connected")
	}
	if AgentConnected(fakeTrustedHookAgent{UserHooked: hooked, present: false, trusted: false}, opts) {
		t.Error("user-hooks agent with missing trust presence reported connected")
	}
	if AgentConnected(fakeTrustedHookAgent{UserHooked: hooked, present: true, trusted: true, err: os.ErrPermission}, opts) {
		t.Error("user-hooks agent with unreadable trust state reported connected")
	}
	if !AgentConnected(fakeTrustedHookAgent{UserHooked: hooked, present: true, trusted: true}, opts) {
		t.Error("approved user-hooks agent reported not connected")
	}

	managedRoot := t.TempDir()
	managedJSON := filepath.Join(managedRoot, "etc", "managed.json")
	if err := os.MkdirAll(filepath.Dir(managedJSON), 0o755); err != nil {
		t.Fatal(err)
	}
	activeCmd := hookmgr.ManagedHookCommand(exe)("session-start")
	activeJSON, err := json.Marshal(map[string]any{
		"hooks": map[string]any{
			"SessionStart": []any{
				map[string]any{"hooks": []any{map[string]any{"type": "command", "command": activeCmd}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedJSON, activeJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	managedAgent := fakeManagedAgent{
		UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "m1"}, Path: filepath.Join(t.TempDir(), "missing.json")},
		managedRel: filepath.Join("etc", "managed.json"),
	}
	if AgentConnected(managedAgent, opts) {
		t.Error("managed agent matched with empty ManagedRoot")
	}
	if !AgentConnected(managedAgent, AgentConnectedOptions{Exe: exe, ManagedRoot: managedRoot}) {
		t.Error("managed JSON hooks agent reported not connected")
	}
	if !AgentConnected(fakeManagedTrustedAgent{fakeManagedAgent: managedAgent, present: true, trusted: false}, AgentConnectedOptions{Exe: exe, ManagedRoot: managedRoot}) {
		t.Error("active managed hooks should report connected regardless of user-hook trust")
	}

	missingBinJSON := filepath.Join(managedRoot, "etc", "missing-bin-managed.json")
	missingCmd := hookmgr.ManagedHookCommand(filepath.Join(t.TempDir(), "missing", "terma"))("session-start")
	missingData, err := json.Marshal(map[string]any{
		"hooks": map[string]any{
			"SessionStart": []any{
				map[string]any{"hooks": []any{map[string]any{"type": "command", "command": missingCmd}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(missingBinJSON, missingData, 0o600); err != nil {
		t.Fatal(err)
	}
	missingManagedAgent := fakeManagedAgent{
		UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "m-missing"}, Path: filepath.Join(t.TempDir(), "missing.json")},
		managedRel: filepath.Join("etc", "missing-bin-managed.json"),
	}
	if AgentConnected(missingManagedAgent, AgentConnectedOptions{Exe: exe, ManagedRoot: managedRoot}) {
		t.Error("managed JSON hooks pointing to missing binary reported connected")
	}

	commentedTOML := filepath.Join(managedRoot, "etc", "requirements.toml")
	if err := os.WriteFile(commentedTOML, []byte("# terma hook --user codex-stop\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tomlAgent := fakeManagedAgent{
		UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "m2"}, Path: filepath.Join(t.TempDir(), "missing.json")},
		managedRel: filepath.Join("etc", "requirements.toml"),
	}
	if AgentConnected(tomlAgent, AgentConnectedOptions{Exe: exe, ManagedRoot: managedRoot}) {
		t.Error("commented-out TOML managed config reported connected")
	}

	disabledJSON := filepath.Join(managedRoot, "etc", "disabled-managed.json")
	if err := os.WriteFile(disabledJSON, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	disabledManagedWithUserHooks := fakeManagedAgent{
		UserHooked: hooked,
		managedRel: filepath.Join("etc", "disabled-managed.json"),
	}
	if AgentConnected(disabledManagedWithUserHooks, AgentConnectedOptions{Exe: exe, ManagedRoot: managedRoot}) {
		t.Error("managed disableAllHooks=true fell through to intact user hooks and reported connected")
	}

	managedOnlyJSON := filepath.Join(managedRoot, "etc", "managed-only.json")
	if err := os.WriteFile(managedOnlyJSON, []byte(`{"allowManagedHooksOnly":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	managedOnlyWithUserHooks := fakeManagedAgent{
		UserHooked: hooked,
		managedRel: filepath.Join("etc", "managed-only.json"),
	}
	if AgentConnected(managedOnlyWithUserHooks, AgentConnectedOptions{Exe: exe, ManagedRoot: managedRoot}) {
		t.Error("managed allowManagedHooksOnly=true fell through to intact user hooks and reported connected")
	}

	managedOnlyActiveJSON := filepath.Join(managedRoot, "etc", "managed-only-active.json")
	managedOnlyActiveData, err := json.Marshal(map[string]any{
		"allowManagedHooksOnly": true,
		"hooks": map[string]any{
			"SessionStart": []any{
				map[string]any{"hooks": []any{map[string]any{"type": "command", "command": activeCmd}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedOnlyActiveJSON, managedOnlyActiveData, 0o600); err != nil {
		t.Fatal(err)
	}
	managedOnlyActiveAgent := fakeManagedAgent{
		UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "m-only-active"}, Path: filepath.Join(t.TempDir(), "missing.json")},
		managedRel: filepath.Join("etc", "managed-only-active.json"),
	}
	if !AgentConnected(managedOnlyActiveAgent, AgentConnectedOptions{Exe: exe, ManagedRoot: managedRoot}) {
		t.Error("managed allowManagedHooksOnly=true with active runnable managed hook reported not connected")
	}

	execFormJSON := filepath.Join(managedRoot, "etc", "exec-managed.json")
	execFormData, err := json.Marshal(map[string]any{
		"hooks": map[string]any{
			"Stop": []any{
				map[string]any{"hooks": []any{map[string]any{"type": "command", "command": exe, "args": []string{"hook", "--user", "stop"}}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(execFormJSON, execFormData, 0o600); err != nil {
		t.Fatal(err)
	}
	execManagedAgent := fakeManagedAgent{
		UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "m3"}, Path: filepath.Join(t.TempDir(), "missing.json")},
		managedRel: filepath.Join("etc", "exec-managed.json"),
	}
	if !AgentConnected(execManagedAgent, AgentConnectedOptions{Exe: exe, ManagedRoot: managedRoot}) {
		t.Error("exec-form managed hooks agent reported not connected")
	}

	cleanDir := t.TempDir()
	clean := agentstest.CleanHooked{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "clean"}, Path: filepath.Join(cleanDir, "settings.json")}}
	cleanEnv := map[string]string{"TERMA_CONFIG_DIR": "/c", "TERMA_STATE_DIR": "/s"}
	cleanPlan, err := clean.PlanUserHooks(cleanDir, hookmgr.UserHookCommandIn(exe, cleanEnv), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(cleanDir, cleanPlan); err != nil {
		t.Fatal(err)
	}
	if !AgentConnected(clean, AgentConnectedOptions{Exe: exe, Env: cleanEnv}) {
		t.Error("clean-env hooks agent reported not connected for matching env")
	}
	if AgentConnected(clean, AgentConnectedOptions{Exe: exe, Env: map[string]string{}}) {
		t.Error("clean-env hooks agent reported connected for different env")
	}

	if AgentConnected(fakePluginAgent{Agent: agentstest.Agent{ID: "p0"}, installed: false}, opts) {
		t.Error("uninstalled plugin agent reported connected")
	}
	if !AgentConnected(fakePluginAgent{Agent: agentstest.Agent{ID: "p1"}, installed: true}, opts) {
		t.Error("installed plugin agent reported not connected")
	}
	if !AgentConnected(fakePluginAgent{Agent: agentstest.Agent{ID: "p2"}, installed: true, token: "old", tokenKnown: true}, opts) {
		t.Error("installed plugin agent with stale relay token reported not connected")
	}
}
