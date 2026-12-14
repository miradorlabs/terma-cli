package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func asRelease(t *testing.T, version string) {
	t.Helper()
	original := testApp.version
	testApp.version = version
	t.Cleanup(func() { testApp.version = original })
	t.Setenv("CI", "")
	t.Setenv("TERMA_NO_UPDATE_CHECK", "")
}

func requireStale(t *testing.T, path string) {
	t.Helper()
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `"exec terma hook statusline"`) {
		t.Fatalf("the stale status line was refreshed:\n%s", data)
	}
}

func TestARelayStartRefreshesTheAgentConfigsAndThenWritesNothing(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "9.9.7")
	statusLine := plantStaleStatusLine(t)
	markReady(t, testApp.stateDir)
	dir := t.TempDir()
	log := daemon.NewLog(dir)
	defer log.Close()
	start := testApp.refreshHooksOnRelayStart(log)
	start(context.Background())
	requireRefreshed(t, statusLine)
	start(context.Background())
	data, err := os.ReadFile(filepath.Join(dir, daemon.LogFile))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "refreshed 1 file(s)"); n != 1 {
		t.Fatalf("the relay log says it refreshed %d times:\n%s", n, data)
	}
}

func TestTeardownWaitsForARefreshInProgress(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	statusLine := plantStaleStatusLine(t)
	unlock, err := selfupdate.LockRefresh(t.Context(), testApp.stateDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := testApp.undoSetup(ctx, io.Discard, true); err == nil || !strings.Contains(err.Error(), "refresh of agent configs") {
		t.Fatalf("undoSetup while a refresh held the lock = %v", err)
	}
	requireStale(t, statusLine)
}

func TestARelayStartRespectsAnOptOut(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "9.9.8")
	t.Setenv("TERMA_NO_UPDATE_CHECK", "1")
	markReady(t, testApp.stateDir)
	statusLine := plantStaleStatusLine(t)
	log := daemon.NewLog(t.TempDir())
	defer log.Close()
	testApp.refreshHooksOnRelayStart(log)(context.Background())
	requireStale(t, statusLine)
}

func TestTheRelaysUpdaterRefreshesTheAgentsWithTheNewBinary(t *testing.T) {
	app := New(builtin.Agents, "1.3.0")
	app.stateDir = t.TempDir()
	var ran [][]string
	app.backgroundStep = func(_ context.Context, _ io.Writer, argv ...string) error {
		ran = append(ran, argv)
		return nil
	}
	install := selfupdate.InstallOn("/home/d/.local/bin/terma", "1.3.0", "linux")
	if pass := app.refreshedHooks(t.Context(), install, daemon.Pass{}); pass != (daemon.Pass{}) || len(ran) != 0 {
		t.Fatalf("a pass that installed nothing ran %v", ran)
	}
	installed := daemon.Pass{Installed: "1.3.1"}
	if pass := app.refreshedHooks(t.Context(), install, installed); pass != installed {
		t.Fatalf("pass = %+v", pass)
	}
	if want := []string{"/home/d/.local/bin/terma", "post-update"}; len(ran) != 1 || !slices.Equal(ran[0], want) {
		t.Fatalf("ran %v, want %v", ran, want)
	}
	if app.refreshedHooks(t.Context(), install, daemon.Pass{Installed: "1.2.9", Replaced: true}); len(ran) != 1 {
		t.Fatalf("a release older than this one, which may not know post-update, ran %v", ran[1:])
	}
}

func TestPostUpdateRefreshesTheAgentsAndLeavesTheFullRefreshToItsRelease(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "9.9.6")
	statusLine := plantStaleStatusLine(t)
	if out, err := runTerma(t, "post-update"); err != nil || out != "" {
		t.Fatalf("post-update before setup = %v, %q", err, out)
	}
	requireStale(t, statusLine)

	markReady(t, testApp.stateDir)
	if out, err := runTerma(t, "post-update"); err != nil || out != "" {
		t.Fatalf("post-update = %v, %q", err, out)
	}
	requireRefreshed(t, statusLine)
	if !selfupdate.NeedsRefresh(testApp.stateDir, "9.9.6") {
		t.Fatal("post-update recorded the release before the relay's own refresh")
	}

	if out, err := runTerma(t, "update", "--refresh"); err != nil {
		t.Fatalf("refresh: %v\n%s", err, out)
	}
	statusLine = plantStaleStatusLine(t)
	if _, err := runTerma(t, "post-update"); err != nil {
		t.Fatal(err)
	}
	requireStale(t, statusLine)
}

func TestTeardownGoesOnWhenTheRefreshLockCannotBeMade(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	if err := os.MkdirAll(testApp.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(testApp.stateDir, selfupdate.Dir), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testApp.undoSetup(t.Context(), io.Discard, true); err != nil {
		t.Fatalf("teardown with a malformed update state = %v", err)
	}
}
