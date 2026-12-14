package refresh

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func TestPostUpdateRefreshesOncePerRelease(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runs := 0
	r := Refresher{StateDir: dir, Version: "v5.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"}),
		Migrate: func(context.Context) ([]string, error) { runs++; return nil, nil }}
	if up, err := r.PostUpdate(t.Context()); !up.Due || err != nil || len(up.Changed) != 1 {
		t.Fatalf("PostUpdate = %+v, %v", up, err)
	}
	if up, err := r.PostUpdate(t.Context()); up.Due || err != nil {
		t.Fatalf("a second PostUpdate under the same release = %+v, %v", up, err)
	}
	if up, _ := r.AfterUpgrade(t.Context()); up.Due {
		t.Fatal("the interactive refresh ran again after PostUpdate settled the release")
	}
	next := r
	next.Version = "v5.1.0"
	if up, err := next.PostUpdate(t.Context()); !up.Due || err != nil {
		t.Fatalf("PostUpdate for the next release = %+v, %v", up, err)
	}
	if runs != 2 {
		t.Fatalf("refreshed %d times, want once per release", runs)
	}
}

func TestPostUpdateLeavesAFailureForTheInteractiveRefresh(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broken := Refresher{StateDir: dir, Version: "v6.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Err: errors.New("busy")})}
	if _, err := broken.PostUpdate(t.Context()); err == nil {
		t.Fatal("PostUpdate hid the failure")
	}
	if !selfupdate.NeedsRefresh(dir, "v6.0.0") {
		t.Fatal("a failed PostUpdate was recorded")
	}
}

func TestPostUpdateLeavesAReadOnlyConfigForTheInteractiveRefreshToReport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ro := &config.ReadOnlyError{Path: "/nix/store/x/settings.json", Err: os.ErrPermission}
	r := Refresher{StateDir: dir, Version: "v7.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "frozen"}, Err: ro})}
	if up, err := r.PostUpdate(t.Context()); err != nil || !up.Due || len(up.ReadOnly) != 1 {
		t.Fatalf("PostUpdate = %+v, %v", up, err)
	}
	if !selfupdate.NeedsRefresh(dir, "v7.0.0") {
		t.Fatal("PostUpdate recorded a release whose config was read-only")
	}
	if up, err := r.AfterUpgrade(t.Context()); err != nil || !up.Due || len(up.ReadOnly) != 1 {
		t.Fatalf("the interactive refresh did not report the read-only config: %+v, %v", up, err)
	}
	if selfupdate.NeedsRefresh(dir, "v7.0.0") {
		t.Fatal("the interactive refresh did not record the release")
	}
}

func TestPostUpdateOfADevelopmentBuildDoesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := Refresher{StateDir: dir, Version: "dev", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"}),
		Migrate: func(context.Context) ([]string, error) { t.Error("a development build refreshed"); return nil, nil }}
	if up, err := r.PostUpdate(t.Context()); up.Due || err != nil {
		t.Fatalf("PostUpdate = %+v, %v", up, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a development build wrote %v", entries)
	}
}

func TestOneRefreshRunsWhileAnotherHoldsTheLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		release := make(chan struct{})
		runs := 0
		r := Refresher{StateDir: dir, Version: "v8.0.0", Agents: agents.New(),
			Migrate: func(context.Context) ([]string, error) { runs++; <-release; return nil, nil }}
		first := make(chan Upgrade, 1)
		go func() {
			up, err := r.PostUpdate(context.Background())
			if err != nil {
				t.Error(err)
			}
			first <- up
		}()
		synctest.Wait()
		if up, err := r.AfterUpgrade(context.Background()); up.Due || err != nil {
			t.Fatalf("a refresh ran while another held the lock: %+v, %v", up, err)
		}
		if up, err := r.PostUpdate(context.Background()); up.Due || err != nil {
			t.Fatalf("a second post-update ran while another held the lock: %+v, %v", up, err)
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
	if up, err := r.PostUpdate(t.Context()); up.Due || err != nil {
		t.Fatalf("PostUpdate on a torn-down machine = %+v, %v", up, err)
	}
	if res, err := r.Hooks(t.Context()); len(res.Changed) != 0 || err != nil {
		t.Fatalf("Hooks on a torn-down machine = %+v, %v", res, err)
	}
	if !selfupdate.NeedsRefresh(dir, "v9.6.0") {
		t.Fatal("a torn-down machine recorded the release")
	}
}
