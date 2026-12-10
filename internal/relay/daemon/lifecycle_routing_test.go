package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func TestEnsureRoutingRelayGatesPreRoutingRelays(t *testing.T) {
	if GateStopWait < 11*time.Second {
		t.Fatalf("GateStopWait = %v, want >= 11s to cover normal relay shutdown", GateStopWait)
	}
	origWait := GateStopWait
	GateStopWait = 120 * time.Millisecond
	t.Cleanup(func() { GateStopWait = origWait })

	t.Run("no relay running succeeds", func(t *testing.T) {
		if err := EnsureRoutingRelay(t.TempDir(), "2.0.0"); err != nil {
			t.Fatalf("EnsureRoutingRelay(idle) = %v, want nil", err)
		}
	})

	t.Run("routing-capable relay succeeds without supersede", func(t *testing.T) {
		stateDir := t.TempDir()
		dir := claim.Dir(stateDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		writeRunInfo(t, dir, RunInfo{PID: os.Getpid(), Version: "2.0.0", Routing: true})
		if err := EnsureRoutingRelay(stateDir, "2.0.0"); err != nil {
			t.Fatalf("EnsureRoutingRelay(routing=true) = %v, want nil", err)
		}
		if _, err := os.Stat(filepath.Join(dir, ReplaceFile)); !os.IsNotExist(err) {
			t.Fatalf("routing-capable relay should not have received ReplaceFile: err=%v", err)
		}
	})

	t.Run("pre-routing relay that refuses to exit blocks activation", func(t *testing.T) {
		stateDir := t.TempDir()
		dir := claim.Dir(stateDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		writeRunInfo(t, dir, RunInfo{PID: os.Getpid(), Version: "0.9.0", Routing: false})
		if err := EnsureRoutingRelay(stateDir, "2.0.0"); err == nil {
			t.Fatal("EnsureRoutingRelay(pre-routing stuck) = nil, want error")
		}
		if _, err := os.Stat(filepath.Join(dir, ReplaceFile)); err != nil {
			t.Fatalf("Supersede did not write ReplaceFile: %v", err)
		}
	})

	t.Run("pre-routing relay that releases lock on supersede succeeds", func(t *testing.T) {
		stateDir := t.TempDir()
		dir := claim.Dir(stateDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		defer func() { <-released }()
		writeRunInfo(t, dir, RunInfo{PID: os.Getpid(), Version: "0.9.0", Routing: false})
		go func() {
			defer close(released)
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(filepath.Join(dir, ReplaceFile)); err == nil {
					unlock()
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			unlock()
		}()
		if err := EnsureRoutingRelay(stateDir, "2.0.0"); err != nil {
			t.Fatalf("EnsureRoutingRelay(exits on supersede) = %v, want nil", err)
		}
	})
}

func writeRunInfo(t *testing.T, dir string, info RunInfo) {
	t.Helper()
	b, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RunFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWithRoutingRelayGateHoldsRelayLockExclusively(t *testing.T) {
	origWait := GateStopWait
	GateStopWait = 120 * time.Millisecond
	t.Cleanup(func() { GateStopWait = origWait })

	t.Run("holds relay lock across fn when idle without spawning", func(t *testing.T) {
		restarted := 0
		origRestart := restartRelay
		restartRelay = func(string, string) { restarted++ }
		t.Cleanup(func() { restartRelay = origRestart })

		stateDir := t.TempDir()
		dir := claim.Dir(stateDir)
		called := false
		if err := WithRoutingRelayGate(stateDir, "2.0.0", func() error {
			called = true
			if unlock, err := flock.TryLock(filepath.Join(dir, LockFile)); err == nil {
				unlock()
				t.Fatal("relay lock was NOT held exclusively inside WithRoutingRelayGate")
			} else if !flock.IsBusy(err) {
				t.Fatalf("unexpected TryLock error: %v", err)
			}
			return nil
		}); err != nil {
			t.Fatalf("WithRoutingRelayGate = %v, want nil", err)
		}
		if !called {
			t.Fatal("fn was not called")
		}
		if restarted != 0 {
			t.Fatalf("restartRelay called %d times when no relay was running; want 0", restarted)
		}
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err != nil {
			t.Fatalf("relay lock stayed held after return: %v", err)
		}
		unlock()
	})

	t.Run("restarts stopped relay after releasing lock even when fn fails", func(t *testing.T) {
		stateDir := t.TempDir()
		dir := claim.Dir(stateDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err != nil {
			t.Fatal(err)
		}
		writeRunInfo(t, dir, RunInfo{PID: os.Getpid(), Version: "2.0.0", Routing: true})
		go func() {
			time.Sleep(30 * time.Millisecond)
			unlock()
		}()

		restarted := 0
		lockFreeOnRestart := false
		origRestart := restartRelay
		restartRelay = func(string, string) {
			restarted++
			if u, err := flock.TryLock(filepath.Join(dir, LockFile)); err == nil {
				lockFreeOnRestart = true
				u()
			}
		}
		t.Cleanup(func() { restartRelay = origRestart })

		wantErr := os.ErrPermission
		left := -1
		if err := WithRoutingRelayGate(stateDir, "2.0.0", func() error {
			left = recordedPID(dir)
			return wantErr
		}); !errors.Is(err, wantErr) {
			t.Fatalf("WithRoutingRelayGate = %v, want %v", err, wantErr)
		}
		if left != 0 {
			t.Fatalf("the gate kept the stopped relay's record (pid %d) after taking the lock", left)
		}
		if restarted != 1 || !lockFreeOnRestart {
			t.Fatalf("restartRelay called=%d lockFreeOnRestart=%v, want 1 and true", restarted, lockFreeOnRestart)
		}
	})

	t.Run("refuses to run fn without lock when routing relay refuses to release", func(t *testing.T) {
		stateDir := t.TempDir()
		dir := claim.Dir(stateDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		writeRunInfo(t, dir, RunInfo{PID: os.Getpid(), Version: "2.0.0", Routing: true})
		called := false
		err = WithRoutingRelayGate(stateDir, "2.0.0", func() error {
			called = true
			return nil
		})
		if err == nil {
			t.Fatal("WithRoutingRelayGate succeeded without acquiring relay lock")
		}
		if called {
			t.Fatal("fn ran while another process still held relay lock")
		}
		if err.Error() != "the running relay did not release its lock in time; retry once it stops" {
			t.Fatalf("unexpected error for routing-capable relay lock timeout: %v", err)
		}
	})
}

func TestWithRoutingRelayGateClearsADeadRelaysRecord(t *testing.T) {
	origWait, origRestart := GateStopWait, restartRelay
	GateStopWait = 2 * time.Second
	restartRelay = func(string, string) {}
	t.Cleanup(func() { GateStopWait, restartRelay = origWait, origRestart })

	t.Run("Stop leaves alone the process a dead relay's record names", func(t *testing.T) {
		stateDir := t.TempDir()
		dir := claim.Dir(stateDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		child := supervisedChild("wait")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Process.Kill() })
		exited := make(chan struct{})
		go func() { _ = child.Wait(); close(exited) }()
		writeRunInfo(t, dir, RunInfo{PID: child.Process.Pid, Version: "2.0.0", Routing: true})

		if err := WithRoutingRelayGate(stateDir, "2.0.0", func() error {
			if pid := relayPID(dir); pid != 0 {
				t.Errorf("relayPID = %d under the gate, want 0 for a dead relay's record", pid)
			}
			Stop(dir)
			return nil
		}); err != nil {
			t.Fatalf("WithRoutingRelayGate = %v, want nil", err)
		}
		select {
		case <-exited:
			t.Fatal("Stop under the gate signalled the process a dead relay's record names")
		case <-time.After(300 * time.Millisecond):
		}
		if _, err := os.Stat(filepath.Join(dir, StopFile)); !os.IsNotExist(err) {
			t.Fatalf("Stop under the gate asked the dead relay's pid to stop through the stop file: %v", err)
		}
	})
}

func TestEnsureRoutingRelayStillStopsAPreRoutingRelayThatOutlivesTheWait(t *testing.T) {
	origWait, origFollow, origOurs := GateStopWait, follow, serviceRunsThis
	GateStopWait = 0
	follow = func(string, string) {}
	serviceRunsThis = func(string, string) bool { return false }
	t.Cleanup(func() { GateStopWait, follow, serviceRunsThis = origWait, origFollow, origOurs })

	stateDir := t.TempDir()
	dir := claim.Dir(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	old := supervisedChild("wait")
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Process.Kill() })
	exited := make(chan struct{})
	go func() { _ = old.Wait(); close(exited) }()
	writeRunInfo(t, dir, RunInfo{PID: old.Process.Pid, Version: "0.9.0"})

	if err := EnsureRoutingRelay(stateDir, "2.0.0"); err == nil {
		t.Fatal("EnsureRoutingRelay = nil while the pre-routing relay's record still holds the lock")
	}
	if runtime.GOOS == "windows" {
		if data, err := os.ReadFile(filepath.Join(dir, StopFile)); err != nil || strings.TrimSpace(string(data)) != strconv.Itoa(old.Process.Pid) {
			t.Fatalf("EnsureRoutingRelay did not ask the pre-routing relay that outlived the wait to stop: %q, %v", data, err)
		}
		return
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("EnsureRoutingRelay never sent SIGTERM to the pre-routing relay that outlived the wait")
	}
}
