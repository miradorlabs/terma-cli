//go:build unix

package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

type declHooked struct{ agentstest.UserHooked }

func (d declHooked) DeclarativeConfig(agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	return declConfig(d.ID, d.Path), nil
}

type declCleanHooked struct{ agentstest.CleanHooked }

func (d declCleanHooked) DeclarativeConfig(agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	return declConfig(d.ID, d.Path), nil
}

func declConfig(id, path string) agents.DeclarativeConfig {
	return agents.DeclarativeConfig{Agent: id, Files: []agents.DeclarativeFile{{Target: "~/.decl/" + filepath.Base(path), Format: "json"}}}
}

type failingPlan struct{ agentstest.UserHooked }

func (failingPlan) PlanUserHooks(string, func(string) string, bool) (hookmgr.Plan, error) {
	return hookmgr.Plan{}, errors.New("needs version 2 or later")
}

func hooked(id, path string, others ...string) agentstest.UserHooked {
	return agentstest.UserHooked{Agent: agentstest.Agent{ID: id}, Path: path, Others: others}
}

func hooksPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func installAt(t *testing.T, a agents.UserHooks, path, terma string, env map[string]string) {
	t.Helper()
	dir := filepath.Dir(path)
	plan, err := a.PlanUserHooks(dir, agents.HookCommand(a, terma, env), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(dir, plan); err != nil {
		t.Fatal(err)
	}
}

func unprivileged(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
}

func lockFile(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
}

func lockedDirLink(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "hooks.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	link := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func checkHooks(t *testing.T, exe string, env map[string]string, as ...agents.UserHooks) Check {
	t.Helper()
	all := make([]agents.Agent, 0, len(as))
	var mine []string
	for _, a := range as {
		all = append(all, a)
		mine = append(mine, a.Name())
	}
	c, ok := AgentHooksCheckIn(context.Background(), agents.New(all...).Support(all...), mine, exe, env)
	if !ok {
		t.Fatal("no agent hooks check")
	}
	return c
}

func wantIn(t *testing.T, what, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("%s %q does not contain %q", what, s, sub)
		}
	}
}

func wantNotIn(t *testing.T, what, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("%s %q contains %q", what, s, sub)
		}
	}
}

func TestAgentHooksCheckReadOnlyHookFile(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	plain := hooksPath(t)
	lockFile(t, plain, 0o444)
	for name, path := range map[string]string{"read-only file": plain, "symlink into a read-only directory": lockedDirLink(t)} {
		c := checkHooks(t, exe, nil, hooked("fake", path))
		if c.Status != Fail || c.Fix == "terma setup" {
			t.Fatalf("%s: %+v", name, c)
		}
		wantIn(t, name+" detail", c.Detail, output.TildePath(path)+": read-only")
		wantIn(t, name+" fix", c.Fix, "update the read-only hook file in your config manager", "make it (or its directory) writable and run `terma setup`")
		wantNotIn(t, name+" fix", c.Fix, "--print-config")
	}
}

func TestAgentHooksCheckReadOnlyDeclarativeCleanAgent(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	store := "/nix/store/0000000000000000000000000000000-terma/bin/terma"
	for _, tc := range []struct {
		name    string
		exe     string
		env     map[string]string
		want    []string
		wantNot []string
	}{
		{"custom terma directories", exe, map[string]string{"TERMA_CONFIG_DIR": "/cfg", "TERMA_STATE_DIR": "/state"},
			[]string{"`terma setup --print-config --harness decl --terma " + exe + "` prints them; add TERMA_CONFIG_DIR, TERMA_STATE_DIR to each decl hook command"},
			[]string{"/cfg", "/state"}},
		{"custom data home", exe, map[string]string{"XDG_DATA_HOME": "/data"},
			[]string{"add XDG_DATA_HOME to each decl hook command"}, []string{"TERMA_", "/data"}},
		{"nix store terma", store, nil,
			[]string{"`terma setup --print-config --harness decl` prints them)"}, []string{"--terma", "to each hook command"}},
	} {
		path := hooksPath(t)
		lockFile(t, path, 0o444)
		a := declCleanHooked{agentstest.CleanHooked{UserHooked: hooked("decl", path)}}
		c := checkHooks(t, tc.exe, tc.env, a)
		if c.Status != Fail {
			t.Fatalf("%s: %+v", tc.name, c)
		}
		wantIn(t, tc.name+" fix", c.Fix, tc.want...)
		wantNotIn(t, tc.name+" fix", c.Fix, tc.wantNot...)
	}
}

func TestAgentHooksCheckPlanErrorsAreNotReadOnly(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	path := hooksPath(t)
	lockFile(t, path, 0o444)
	broken := failingPlan{hooked("broken", path)}
	c := checkHooks(t, exe, nil, broken)
	if c.Status != Fail || c.Fix != "terma setup" {
		t.Fatalf("plan error alone: %+v", c)
	}
	wantNotIn(t, "plan error detail", c.Detail, "read-only")
	wantIn(t, "plan error detail", c.Detail, "needs version 2 or later")

	other := hooksPath(t)
	lockFile(t, other, 0o444)
	c = checkHooks(t, exe, nil, broken, hooked("fake", other))
	wantIn(t, "paired fix", c.Fix, "update the read-only hook file in your config manager")
	wantNotIn(t, "paired fix", c.Fix, "writable hook files")
	wantNotIn(t, "paired detail", c.Detail, "needs version 2 or later: read-only")
}

func TestAgentHooksCheckUnreadableHookFileIsNotReadOnly(t *testing.T) {
	unprivileged(t)
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	path := hooksPath(t)
	if err := os.WriteFile(path, []byte(`{"hooks":`), 0o644); err != nil {
		t.Fatal(err)
	}
	lockFile(t, path, 0o000)
	c := checkHooks(t, exe, nil, hooked("fake", path))
	if c.Status != Fail || c.Fix != "terma setup" {
		t.Fatalf("unreadable file: %+v", c)
	}
	wantNotIn(t, "unreadable detail", c.Detail, "read-only")
}

func TestAgentHooksCheckReadOnlyHooksRunAnotherTerma(t *testing.T) {
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	otherBin := t.TempDir()
	other := binary(t, filepath.Join(otherBin, "terma"))
	t.Setenv("PATH", otherBin)
	for name, terma := range map[string]string{"full path": other, "bare name on PATH": "terma"} {
		path := hooksPath(t)
		a := declHooked{hooked("decl", path)}
		installAt(t, a, path, terma, nil)
		lockFile(t, path, 0o444)
		c := checkHooks(t, exe, nil, a)
		if c.Status != Warn {
			t.Fatalf("%s: %+v", name, c)
		}
		wantIn(t, name+" detail", c.Detail, output.TildePath(path)+": read-only, runs "+output.TildePath(other))
		wantIn(t, name+" fix", c.Fix, "--print-config --harness decl --terma "+exe, "update the read-only hook file")
	}
}

func TestAgentHooksCheckMixedRunOtherAndMissing(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	other := binary(t, filepath.Join(t.TempDir(), "other", "terma"))
	missing := hooksPath(t)
	ranOther := hooksPath(t)
	one := declHooked{hooked("decl", missing, ranOther)}
	installAt(t, one, ranOther, other, nil)
	lockFile(t, ranOther, 0o444)
	for name, as := range map[string][]agents.UserHooks{
		"one agent":  {one},
		"two agents": {hooked("fake", missing), declHooked{hooked("decl", ranOther)}},
	} {
		c := checkHooks(t, exe, nil, as...)
		if c.Status != Fail {
			t.Fatalf("%s: %+v", name, c)
		}
		wantIn(t, name+" detail", c.Detail, output.TildePath(missing), output.TildePath(ranOther)+": read-only, runs "+output.TildePath(other))
		wantNotIn(t, name+" detail", c.Detail, output.TildePath(missing)+": read-only")
		wantIn(t, name+" fix", c.Fix, "run `terma setup` for writable hook files", "update read-only ones in your config manager", "--print-config --harness decl")
	}
}

func TestAgentHooksCheckMixedMissingFiles(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	writable := hooksPath(t)
	locked := hooksPath(t)
	lockFile(t, locked, 0o444)
	for name, as := range map[string][]agents.UserHooks{
		"one agent":  {declHooked{hooked("decl", writable, locked)}},
		"two agents": {hooked("fake", writable), declHooked{hooked("decl", locked)}},
	} {
		c := checkHooks(t, exe, nil, as...)
		if c.Status != Fail {
			t.Fatalf("%s: %+v", name, c)
		}
		wantIn(t, name+" detail", c.Detail, output.TildePath(locked)+": read-only", output.TildePath(writable))
		wantNotIn(t, name+" detail", c.Detail, output.TildePath(writable)+": read-only")
		wantIn(t, name+" fix", c.Fix, "run `terma setup` for writable hook files", "`terma setup --print-config --harness decl --terma "+exe+"` prints them", "or make them (or their directories) writable first")
	}
}

func TestAgentHooksCheckSeveralReadOnlyFiles(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	first, second := hooksPath(t), hooksPath(t)
	lockFile(t, first, 0o444)
	lockFile(t, second, 0o444)
	c := checkHooks(t, exe, nil, hooked("fake", first), hooked("other", second))
	if c.Status != Fail {
		t.Fatalf("%+v", c)
	}
	wantIn(t, "fix", c.Fix, "update the read-only hook files in your config manager", "make them (or their directories) writable and run `terma setup`")
}

func TestAgentHooksCheckReadOnlyHooksInPlacePass(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	path := hooksPath(t)
	a := declHooked{hooked("decl", path)}
	installAt(t, a, path, exe, nil)
	lockFile(t, path, 0o444)
	if c := checkHooks(t, exe, nil, a); c.Status != Pass || c.Fix != "" {
		t.Fatalf("read-only hooks in place: %+v", c)
	}
}

func TestAgentHooksCheckEnvNoteNamesOnlyCleanAgents(t *testing.T) {
	t.Parallel()
	exe := binary(t, filepath.Join(t.TempDir(), "bin", "terma"))
	cleanPath, plainPath, otherPath := hooksPath(t), hooksPath(t), hooksPath(t)
	for _, p := range []string{cleanPath, plainPath, otherPath} {
		lockFile(t, p, 0o444)
	}
	env := map[string]string{"TERMA_STATE_DIR": "/state"}
	clean := declCleanHooked{agentstest.CleanHooked{UserHooked: hooked("decl", cleanPath)}}
	c := checkHooks(t, exe, env, clean, declHooked{hooked("plain", plainPath)})
	wantIn(t, "fix", c.Fix, "--harness decl,plain", "add TERMA_STATE_DIR to each decl hook command")
	wantNotIn(t, "fix", c.Fix, "plain hook command", "/state")

	c = checkHooks(t, exe, env, agentstest.CleanHooked{UserHooked: hooked("bare", otherPath)}, declHooked{hooked("plain", plainPath)})
	wantIn(t, "fix", c.Fix, "--harness plain")
	wantNotIn(t, "fix", c.Fix, "TERMA_STATE_DIR")
}
