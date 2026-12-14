package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func relayRefreshApp(t *testing.T, a agents.Agent) *App {
	t.Helper()
	sandboxMachine(t)
	t.Setenv("CI", "")
	t.Setenv("TERMA_NO_UPDATE_CHECK", "")
	app := &App{dir: t.TempDir(), stateDir: t.TempDir(), agents: agents.New(a), version: "1.2.3", binaryRead: true}
	markReady(t, app.stateDir)
	return app
}

type stalingAgent struct {
	agentstest.Agent
	stale *bool
}

func (a stalingAgent) RefreshMachine() (string, bool, error) {
	changed := *a.stale
	*a.stale = false
	return "/settings", changed, nil
}

func TestRelayStartRefreshesWhatIsStaleAndLeavesTheReleaseToTheInteractiveRefresh(t *testing.T) {
	stale := true
	app := relayRefreshApp(t, stalingAgent{Agent: agentstest.Agent{ID: "a"}, stale: &stale})
	dir, err := daemon.Dir(app.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim.TokenPath(app.stateDir), []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		cmd := app.newRelayRunCommand()
		cmd.SetArgs([]string{"--addr", "127.0.0.1:0", "--idle", "1ms", "--quiet"})
		err := cmd.ExecuteContext(ctx)
		cancel()
		if err != nil || !selfupdate.NeedsRefresh(app.stateDir, app.version) {
			t.Fatalf("start %d: %v; the relay recorded the release from its own environment", i, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, daemon.LogFile))
	if err != nil || strings.Count(string(data), "refreshed 1 file(s)") != 1 {
		t.Fatalf("relay log: %v\n%s", err, data)
	}
	var out bytes.Buffer
	app.refreshAfterUpgrade(t.Context(), &out)
	if selfupdate.NeedsRefresh(app.stateDir, app.version) {
		t.Fatalf("the interactive refresh did not record the release: %s", &out)
	}
	app.refreshOnRelayStart(t.Context(), daemon.NewLog(t.TempDir()), nil)
	stale = true
	app.refreshOnRelayStart(t.Context(), daemon.NewLog(t.TempDir()), nil)
	if !stale {
		t.Fatal("a relay start refreshed a recorded release")
	}
}

func TestRelayStartLeavesFailuresForRetry(t *testing.T) {
	for _, tc := range []struct {
		name             string
		agent, migration error
	}{
		{"agent", errors.New("busy"), nil},
		{"migration", nil, errors.New("busy")},
		{"read-only", &config.ReadOnlyError{Path: "/settings", Err: os.ErrPermission}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := relayRefreshApp(t, agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Err: tc.agent})
			dir := t.TempDir()
			log := daemon.NewLog(dir)
			app.refreshOnRelayStart(t.Context(), log, tc.migration)
			log.Close()
			data, err := os.ReadFile(filepath.Join(dir, daemon.LogFile))
			if err != nil || !strings.Contains(string(data), "could not refresh") || !selfupdate.NeedsRefresh(app.stateDir, app.version) {
				t.Fatalf("expected a logged failure and no marker: %v\n%s", err, data)
			}
			if tc.name == "read-only" {
				var out bytes.Buffer
				app.refreshAfterUpgrade(t.Context(), &out)
				if !strings.Contains(out.String(), "read-only") || selfupdate.NeedsRefresh(app.stateDir, app.version) {
					t.Fatalf("interactive refresh did not report and settle the read-only file: %s", &out)
				}
			}
		})
	}
}

func TestRelayStartDefersStaleServiceRepair(t *testing.T) {
	if !service.Supported() {
		t.Skip("no relay service")
	}
	app := relayRefreshApp(t, agentstest.Agent{ID: "a"})
	path, _ := daemon.ServiceInstalled(app.stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	app.refreshOnRelayStart(t.Context(), nil, nil)
	if got, err := os.ReadFile(path); err != nil || string(got) != "stale" || !selfupdate.NeedsRefresh(app.stateDir, app.version) {
		t.Fatalf("relay replaced or settled its own stale service: %q, %v", got, err)
	}
}

func TestRelayStartSkipsDevAndOptOut(t *testing.T) {
	app := relayRefreshApp(t, agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/settings"})
	app.version = "dev"
	app.refreshOnRelayStart(t.Context(), nil, nil)
	app.version = "1.2.3"
	t.Setenv("TERMA_NO_UPDATE_CHECK", "1")
	app.refreshOnRelayStart(t.Context(), nil, nil)
	if _, err := os.Stat(filepath.Join(app.stateDir, selfupdate.Dir)); !os.IsNotExist(err) {
		t.Fatalf("unexpected update state: %v", err)
	}
}

type blockingRefresh struct {
	agentstest.Agent
	runs    int
	release chan struct{}
}

func (a *blockingRefresh) RefreshMachine() (string, bool, error) {
	a.runs++
	if a.runs == 1 {
		<-a.release
	}
	return "/settings", true, nil
}

func TestRelayStartExcludesConcurrentRelayAndInteractiveRefresh(t *testing.T) {
	a := &blockingRefresh{Agent: agentstest.Agent{ID: "a"}}
	app := relayRefreshApp(t, a)
	synctest.Test(t, func(t *testing.T) {
		a.release = make(chan struct{})
		go app.refreshOnRelayStart(t.Context(), nil, nil)
		synctest.Wait()
		app.refreshOnRelayStart(t.Context(), nil, nil)
		var out bytes.Buffer
		app.refreshAfterUpgrade(t.Context(), &out)
		if a.runs != 1 || out.Len() != 0 || !selfupdate.NeedsRefresh(app.stateDir, app.version) {
			t.Errorf("while relay was refreshing: %d runs, output %q", a.runs, &out)
		}
		close(a.release)
		synctest.Wait()
		app.refreshAfterUpgrade(t.Context(), &out)
		if a.runs != 2 || selfupdate.NeedsRefresh(app.stateDir, app.version) {
			t.Fatalf("once the relay let go: %d runs, recorded %v", a.runs, !selfupdate.NeedsRefresh(app.stateDir, app.version))
		}
	})
}
