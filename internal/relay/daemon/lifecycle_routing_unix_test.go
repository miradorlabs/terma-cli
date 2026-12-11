//go:build unix

package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func TestEnsureRoutingRelaySparesTheRoutingRelayThatTookOver(t *testing.T) {
	origWait, origFollow, origOurs := GateStopWait, follow, serviceRunsThis
	GateStopWait = 0
	serviceRunsThis = func(string, string) bool { return false }
	var superseded atomic.Bool
	follow = func(string, string) { superseded.Store(true) }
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

	successor := supervisedChild("wait")
	if err := successor.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = successor.Process.Kill() })
	exited := make(chan struct{})
	go func() { _ = successor.Wait(); close(exited) }()

	takeover := filepath.Join(dir, "takeover.json")
	writeRunInfo(t, dir, RunInfo{PID: successor.Process.Pid, Version: "2.0.0", Routing: true})
	if err := os.Rename(filepath.Join(dir, RunFile), takeover); err != nil {
		t.Fatal(err)
	}
	preRouting, err := json.Marshal(RunInfo{PID: os.Getpid(), Version: "0.9.0"})
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, RunFile)
	if err := unix.Mkfifo(record, 0o600); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	tookOver, served := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(served)
		for n := 0; !stop.Load(); n++ {
			w, err := os.OpenFile(record, os.O_WRONLY, 0)
			if err != nil {
				return
			}
			last := superseded.Load()
			next := takeover
			if !last {
				next = filepath.Join(dir, "record-"+strconv.Itoa(n))
				_ = unix.Mkfifo(next, 0o600)
			}
			_ = os.Rename(next, record)
			_, _ = w.Write(preRouting)
			if last {
				close(tookOver)
			}
			_ = w.Close()
			if last {
				return
			}
		}
	}()
	t.Cleanup(func() {
		stop.Store(true)
		if r, err := os.OpenFile(record, os.O_RDONLY|unix.O_NONBLOCK, 0); err == nil {
			_ = r.Close()
		}
		<-served
	})

	if err := EnsureRoutingRelay(stateDir, "2.0.0"); err != nil {
		t.Fatalf("EnsureRoutingRelay = %v, want nil once a routing relay holds the lock", err)
	}
	select {
	case <-tookOver:
	default:
		t.Fatal("the routing relay never took over between the wait and the signal")
	}
	select {
	case <-exited:
		t.Fatal("EnsureRoutingRelay sent SIGTERM to the routing relay that took over after the wait")
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(dir, StopFile)); !os.IsNotExist(err) {
		t.Fatalf("EnsureRoutingRelay asked a relay to stop through the stop file: %v", err)
	}
}
