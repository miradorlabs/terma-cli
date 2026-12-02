//go:build unix

package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func TestAgentHooksCheckBareNameAndStorePaths(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	fake := agentstest.UserHooked{ID: "fake", Path: path}
	reg := agents.New(fake).Support(fake)
	bin := filepath.Join(t.TempDir(), "bin")
	exe := binary(t, filepath.Join(bin, "terma"))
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
	check := func(exe string, want Status, contains string) {
		t.Helper()
		c, ok := AgentHooksCheck(ctx, reg, []string{"fake"}, exe)
		if !ok || c.Status != want || !strings.Contains(c.Detail, contains) {
			t.Fatalf("check = %+v, %v; want %v naming %q", c, ok, want, contains)
		}
	}

	t.Setenv("PATH", bin)
	install("terma")
	check(exe, Pass, "find terma on PATH")
	other := binary(t, filepath.Join(t.TempDir(), "other", "terma"))
	check(other, Warn, exe)

	t.Setenv("PATH", t.TempDir())
	check(exe, Fail, "out of date")

	t.Setenv("PATH", bin)
	store := "/nix/store/0000000000000000000000000000000-terma/bin/terma"
	install(store)
	check(exe, Fail, "out of date")

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	install(exe)
	check(exe, Pass, "fake")
	if c, _ := AgentHooksCheck(ctx, reg, []string{"fake"}, exe); strings.Contains(c.Detail, "PATH") {
		t.Fatalf("a full-path hook got the PATH note: %+v", c)
	}
}
