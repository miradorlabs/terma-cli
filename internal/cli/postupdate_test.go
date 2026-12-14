package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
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

func TestPostUpdateRefreshesOncePerRelease(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "9.9.9")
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
	if selfupdate.NeedsRefresh(testApp.stateDir, "9.9.9") {
		t.Fatal("post-update did not record the release")
	}

	statusLine = plantStaleStatusLine(t)
	if _, err := runTerma(t, "post-update"); err != nil {
		t.Fatal(err)
	}
	requireStale(t, statusLine)
}

func TestPostUpdateRespectsAnOptOut(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "9.9.8")
	t.Setenv("TERMA_NO_UPDATE_CHECK", "1")
	statusLine := plantStaleStatusLine(t)
	markReady(t, testApp.stateDir)
	if _, err := runTerma(t, "post-update"); err != nil {
		t.Fatal(err)
	}
	requireStale(t, statusLine)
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

func TestPostUpdateLeavesTheFullRefreshToARunningRelayOfAnEarlierRelease(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	t.Chdir(t.TempDir())
	dir, err := daemon.Dir(testApp.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim.TokenPath(testApp.stateDir), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan daemon.Result, 1)
	go func() {
		res, err := daemon.Run(ctx, daemon.Config{StateDir: testApp.stateDir, Addr: "127.0.0.1:0", Idle: time.Hour, Version: "1.2.0",
			Engine: relay.Options{Dir: filepath.Join(dir, relay.OutboxDir)}})
		if err != nil {
			t.Error(err)
		}
		done <- res
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	awaitRelayRecord(t, dir, 15*time.Second, done)

	asRelease(t, "1.3.0")
	markReady(t, testApp.stateDir)
	statusLine := plantStaleStatusLine(t)
	if _, err := runTerma(t, "post-update"); err != nil {
		t.Fatal(err)
	}
	requireRefreshed(t, statusLine)
	if !selfupdate.NeedsRefresh(testApp.stateDir, "1.3.0") {
		t.Fatal("post-update recorded the release while the relay of 1.2.0 still had to quiesce and refresh")
	}
	select {
	case res := <-done:
		t.Fatalf("post-update stopped the relay of the earlier release: %+v", res)
	case <-time.After(1500 * time.Millisecond):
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

func TestPostUpdateTreatsARelayThatHasNotRecordedItsVersionAsAnotherVersion(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "1.4.0")
	markReady(t, testApp.stateDir)
	dir, err := daemon.Dir(testApp.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if testApp.otherRelayRunning() {
		t.Fatal("a relay was running before any took the lock")
	}
	unlock, err := flock.TryLock(filepath.Join(dir, daemon.LockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, _, err := testApp.postUpdateRefresher().RelayService(t.Context()); !errors.Is(err, errOtherRelay) {
		t.Fatalf("the full refresh's relay step with a relay starting = %v, want errOtherRelay", err)
	}
	statusLine := plantStaleStatusLine(t)
	if _, err := runTerma(t, "post-update"); err != nil {
		t.Fatal(err)
	}
	requireRefreshed(t, statusLine)
	if !selfupdate.NeedsRefresh(testApp.stateDir, "1.4.0") {
		t.Fatal("post-update recorded the release while a relay was still starting")
	}
}

func TestPostUpdateTreatsAWaitingRelayAsAnotherVersion(t *testing.T) {
	useConfigDir(t, t.TempDir())
	asRelease(t, "1.4.1")
	dir, err := daemon.Dir(testApp.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, waiter := range []string{daemon.ServiceWaitFile, daemon.FollowLockFile} {
		unlock, err := flock.TryLock(filepath.Join(dir, waiter))
		if err != nil {
			t.Fatal(err)
		}
		if !testApp.otherRelayRunning() {
			t.Errorf("a relay waiting on %s was not counted", waiter)
		}
		unlock()
	}
	if testApp.otherRelayRunning() {
		t.Fatal("a relay was counted with none running or waiting")
	}
}
