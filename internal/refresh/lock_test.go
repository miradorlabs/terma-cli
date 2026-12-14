package refresh

import (
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func TestRunRechecksSetupAfterWaitingForTheLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ready atomic.Bool
		ready.Store(true)
		r := Refresher{StateDir: t.TempDir(), Version: "v9.6.0", Agents: agents.New(), Ready: ready.Load}
		unlock, err := selfupdate.LockRefresh(t.Context(), r.StateDir, true)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := r.Run(t.Context())
			done <- err
		}()
		synctest.Wait()
		ready.Store(false)
		unlock()
		if err := <-done; !errors.Is(err, ErrTornDown) {
			t.Fatalf("Run after teardown = %v, want ErrTornDown", err)
		}
	})
}

func TestNoRefreshRunsOnceTheMachineIsTornDown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := Refresher{StateDir: dir, Version: "v9.6.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"}),
		Ready: func() bool { return false }}
	if _, err := r.Run(t.Context()); !errors.Is(err, ErrTornDown) {
		t.Fatalf("Run on a torn-down machine = %v", err)
	}
	if up, err := r.AfterUpgrade(t.Context()); up.Due || err != nil {
		t.Fatalf("AfterUpgrade on a torn-down machine = %+v, %v", up, err)
	}
	if !selfupdate.NeedsRefresh(dir, "v9.6.0") {
		t.Fatal("a torn-down machine recorded the release")
	}
}
