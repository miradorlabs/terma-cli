package refresh

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func TestOneRefreshRunsWhileAnotherHoldsTheLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		release := make(chan struct{})
		runs := 0
		r := Refresher{StateDir: dir, Version: "v8.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"}),
			Migrate: func(context.Context) ([]string, error) { runs++; <-release; return nil, nil }}
		first := make(chan Upgrade, 1)
		go func() {
			up, err := r.AfterUpgrade(context.Background())
			if err != nil {
				t.Error(err)
			}
			first <- up
		}()
		synctest.Wait()
		if up, err := r.AfterUpgrade(context.Background()); up.Due || err != nil {
			t.Fatalf("a refresh ran while another held the lock: %+v, %v", up, err)
		}
		if res, err := r.Hooks(context.Background()); len(res.Changed) != 0 || err != nil {
			t.Fatalf("a relay start refreshed while another held the lock: %+v, %v", res, err)
		}
		close(release)
		if up := <-first; !up.Due {
			t.Fatalf("the refresh holding the lock = %+v", up)
		}
		if runs != 1 {
			t.Fatalf("refreshed %d times, want 1", runs)
		}
		if selfupdate.NeedsRefresh(dir, "v8.0.0") {
			t.Fatal("the refresh holding the lock did not record the release")
		}
	})
}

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

func TestARelayStartRefreshesOnlyTheAgentsAndLeavesTheReleaseOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := Refresher{StateDir: dir, Version: "v9.5.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"}),
		RelayService: func(context.Context) (string, bool, error) {
			t.Error("a relay start refreshed the relay's service")
			return "", false, nil
		},
		Migrate: func(context.Context) ([]string, error) { t.Error("a relay start migrated state"); return nil, nil }}
	if res, err := r.Hooks(t.Context()); err != nil || len(res.Changed) != 1 {
		t.Fatalf("Hooks = %+v, %v", res, err)
	}
	if !selfupdate.NeedsRefresh(dir, "v9.5.0") {
		t.Fatal("a relay start recorded the release before the service and migration were refreshed")
	}
	dev := r
	dev.Version = "dev"
	if res, err := dev.Hooks(t.Context()); err != nil || len(res.Changed) != 0 {
		t.Fatalf("a development build's relay start = %+v, %v", res, err)
	}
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
	if res, err := r.Hooks(t.Context()); len(res.Changed) != 0 || err != nil {
		t.Fatalf("Hooks on a torn-down machine = %+v, %v", res, err)
	}
	if !selfupdate.NeedsRefresh(dir, "v9.6.0") {
		t.Fatal("a torn-down machine recorded the release")
	}
}

func TestARelayStartFailureOrReadOnlyConfigLeavesTheReleaseOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ro := &config.ReadOnlyError{Path: "/nix/store/x/settings.json", Err: os.ErrPermission}
	r := Refresher{StateDir: dir, Version: "v7.0.0", Agents: agents.New(
		agentstest.Refreshing{Agent: agentstest.Agent{ID: "frozen"}, Err: ro},
		agentstest.Refreshing{Agent: agentstest.Agent{ID: "broken"}, Err: errors.New("busy")},
	)}
	if res, err := r.Hooks(t.Context()); err == nil || len(res.ReadOnly) != 1 {
		t.Fatalf("Hooks = %+v, %v", res, err)
	}
	if !selfupdate.NeedsRefresh(dir, "v7.0.0") {
		t.Fatal("a failed refresh of the agents recorded the release")
	}
	if up, _ := r.AfterUpgrade(t.Context()); !up.Due || len(up.ReadOnly) != 1 {
		t.Fatalf("the interactive refresh did not retry and report the read-only config: %+v", up)
	}
}
