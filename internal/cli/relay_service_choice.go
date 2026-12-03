package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

func (app *App) relayServiceWanted(flag string) bool {
	dir, err := daemon.Dir(app.stateDir)
	if err != nil {
		return false
	}
	marker := filepath.Join(dir, daemon.NoServiceFile)
	switch flag {
	case "off":
		_ = os.MkdirAll(dir, 0o700)
		_ = config.WriteFileAtomic(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
		return false
	case "on":
		_ = os.Remove(marker)
	default:
		if _, err := os.Stat(marker); err == nil {
			return false
		}
	}
	if os.Getenv("TERMA_RELAY_SERVICE") == "0" {
		return false
	}
	if !realTerma() {
		return false
	}
	return service.Supported()
}

func (app *App) ensureRelay(ctx context.Context, flag, env string, report func(warn bool, what string)) {
	dir, err := daemon.Dir(app.stateDir)
	if err == nil {
		_ = daemon.RecordEnv(dir)
	}
	running, isRunning := daemon.RunningRelay(dir)
	foreign := foreignRelay(running, isRunning, env)
	if !app.relayServiceWanted(flag) {
		if flag == "off" {
			_, _ = daemon.RemoveService(ctx, app.stateDir)
		}
		if foreign && realTerma() {
			daemon.Stop(dir)
		}
		report(false, "starts when an agent needs it")
		daemon.Spawn(app.stateDir, app.version)
		return
	}
	state := daemon.CheckServiceHere(app.stateDir)
	if keepService(state, foreign, flag) {
		if err := daemon.StartService(ctx, app.stateDir); err != nil {
			report(true, "could not start in the background ("+err.Error()+"); it starts when an agent needs it")
			if !isRunning {
				daemon.Spawn(app.stateDir, app.version)
			}
			return
		}
		report(false, "running in the background")
		if isRunning && running.Launch != daemon.LaunchService {
			daemon.Stop(dir)
		}
		app.awaitServiceRelay(dir)
		return
	}
	if _, err := daemon.InstallService(ctx, app.stateDir); err != nil {
		report(true, "could not run in the background ("+err.Error()+"); it starts when an agent needs it")
		daemon.Spawn(app.stateDir, app.version)
		return
	}
	switch {
	case state.Installed && !state.Current:
		report(false, "running in the background (its service was out of date and is rewritten for this terma)")
	case foreign:
		report(false, "running in the background (replaced a relay that could not deliver for this profile)")
	default:
		report(false, "running in the background")
	}
	app.awaitServiceRelay(dir)
}

func (app *App) awaitServiceRelay(dir string) {
	if !daemon.AwaitRelay(dir, daemon.ServiceStartWait) {
		daemon.Spawn(app.stateDir, app.version)
	}
}

func foreignRelay(running daemon.RunInfo, ok bool, env string) bool {
	return ok && (!running.Routing || (running.Environment != "" && env != "" && running.Environment != env))
}

func keepService(state daemon.ServiceState, foreign bool, flag string) bool {
	return state.Installed && state.Current && !foreign && flag != "on"
}

func realTerma() bool { return !testing.Testing() }
