package doctor

import (
	"context"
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

func TestAgentHooksCheckKeepsTheDataDirectoryTheHooksWereGiven(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	clean := agentstest.CleanHooked{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "clean"}, Path: path}}
	reg := agents.New(clean).Support(clean)
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	plan, err := clean.PlanUserHooks(dir, hookmgr.UserHookCommandIn(exe, map[string]string{"XDG_DATA_HOME": "/data"}), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(dir, plan); err != nil {
		t.Fatal(err)
	}
	if c, ok := AgentHooksCheckIn(ctx, reg, []string{"clean"}, exe, map[string]string{}); !ok || c.Status != Pass {
		t.Fatalf("a shell without XDG_DATA_HOME failed the installed hooks: %+v", c)
	}
}
