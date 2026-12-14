package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/refresh"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

func (app *App) refresher() refresh.Refresher {
	return refresh.Refresher{ConfigDir: app.dir, StateDir: app.stateDir, Getenv: os.Getenv, Agents: app.agents, Version: app.version, RelayService: app.refreshRelayService, Migrate: app.migrateServerKeyRouting, Ready: app.stateReady}
}

func (app *App) refreshRelayService(ctx context.Context) (path string, changed bool, err error) {
	if realTerma() && service.Supported() {
		path, changed, err = daemon.RefreshService(ctx, app.stateDir)
	}
	daemon.Supersede(app.stateDir, app.version)
	if gerr := daemon.EnsureRoutingRelay(app.stateDir, app.version); gerr != nil && err == nil {
		err = gerr
	}
	return path, changed, err
}

func (app *App) runRefresh(ctx context.Context, out io.Writer) error {
	if !app.stateReady() {
		return errTornDown
	}
	out = style.Highlight(out)
	res, err := app.refresher().Run(ctx)
	if errors.Is(err, refresh.ErrTornDown) {
		return errTornDown
	}
	switch {
	case len(res.Changed) > 0:
		fmt.Fprintf(out, "Refreshed for terma %s:\n", app.version)
		for _, p := range res.Changed {
			fmt.Fprintf(out, "  updated %s\n", p)
		}
	case len(res.ReadOnly) == 0:
		fmt.Fprintf(out, "Nothing to refresh: what terma installed already matches %s.\n", app.version)
	}
	printReadOnlyRefresh(out, res.ReadOnly)
	return err
}

func printReadOnlyRefresh(out io.Writer, readOnly []*config.ReadOnlyError) {
	for _, ro := range readOnly {
		fmt.Fprintf(out, "  ! %s\n", readOnlySetupHint(ro.Path))
	}
}

func (app *App) refreshAfterUpgrade(ctx context.Context, out io.Writer) {
	if !app.stateReady() {
		return
	}
	out = style.Highlight(out)
	up, err := app.refresher().AfterUpgrade(ctx)
	if !up.Due {
		return
	}
	if len(up.Changed) > 0 {
		fmt.Fprintf(out, "terma %s refreshed %d file(s) an earlier version installed.\n", app.version, len(up.Changed))
	}
	printReadOnlyRefresh(out, up.ReadOnly)
	if err != nil {
		fmt.Fprintf(out, "terma %s could not refresh what an earlier version installed (%v). Run `terma update` to retry.\n", app.version, err)
	}
}

func (app *App) newPostUpdateCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "post-update",
		Short:  "Refresh what an earlier version installed, once per release; an update runs it by itself",
		Hidden: true,
		Args:   cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			app.postUpdateRefresh(cmd.Context())
		},
	}
}

func (app *App) postUpdateRefresh(ctx context.Context) {
	if !app.stateReady() || selfupdate.OptedOut(os.Getenv) {
		return
	}
	log := daemon.NewLog(claim.Dir(app.stateDir))
	defer log.Close()
	if app.otherRelayRunning() {
		res, err := app.refresher().Hooks(ctx)
		app.logRefresh(log, res.Changed, res.ReadOnly, err)
		return
	}
	up, err := app.postUpdateRefresher().PostUpdate(ctx)
	app.logRefresh(log, up.Changed, up.ReadOnly, err)
}

var errOtherRelay = errors.New("a relay of another terma version took over; it refreshes once it has updated and quiesced")

func (app *App) postUpdateRefresher() refresh.Refresher {
	r := app.refresher()
	relayService := r.RelayService
	r.RelayService = func(ctx context.Context) (string, bool, error) {
		if app.otherRelayRunning() {
			return "", false, errOtherRelay
		}
		return relayService(ctx)
	}
	return r
}

func (app *App) otherRelayRunning() bool {
	dir := claim.Dir(app.stateDir)
	if daemon.ServiceWaiting(dir) {
		return true
	}
	running, ok := daemon.RunningRelay(dir)
	return daemon.Running(dir) && (!ok || running.Version != app.version)
}

func (app *App) logRefresh(log *daemon.Log, changed []string, readOnly []*config.ReadOnlyError, err error) {
	if len(changed) > 0 {
		log.Printf("terma %s refreshed %d file(s) an earlier version installed", app.version, len(changed))
	}
	for _, ro := range readOnly {
		log.Printf("terma %s could not refresh %s: it is read-only; the next terma command says how to fix it", app.version, ro.Path)
	}
	if err != nil {
		log.Printf("terma %s could not refresh what an earlier version installed (%v); the next terma command retries", app.version, err)
	}
}

func (app *App) runPostUpdate(ctx context.Context, terma string) {
	if terma == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	if err := app.backgroundStep(ctx, io.Discard, terma, "post-update"); err != nil {
		log := daemon.NewLog(claim.Dir(app.stateDir))
		defer log.Close()
		log.Printf("terma could not run %s post-update: %v", terma, err)
	}
}

func (app *App) refreshHooksOnRelayStart(log *daemon.Log) func(context.Context) {
	return func(ctx context.Context) {
		if selfupdate.OptedOut(os.Getenv) {
			return
		}
		res, err := app.refresher().Hooks(ctx)
		app.logRefresh(log, res.Changed, res.ReadOnly, err)
	}
}
