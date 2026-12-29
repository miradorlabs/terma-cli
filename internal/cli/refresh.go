package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/refresh"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

func (app *App) refresher() refresh.Refresher {
	return refresh.Refresher{
		ConfigDir: app.dir, StateDir: app.stateDir, Getenv: os.Getenv, Agents: app.agents, Version: app.version,
		RelayService: app.refreshRelayService, Migrate: app.migrateServerKeyRouting, Ready: app.stateReady,
		CoachGuide: app.syncCoachGuide,
	}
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
	case len(res.ReadOnly) == 0 && err == nil:
		fmt.Fprintf(out, "Nothing to refresh: what terma installed already matches %s.\n", app.version)
	}
	printReadOnlyRefresh(out, res.ReadOnly)
	_ = app.printHookApprovals(out)
	return err
}

func (app *App) printHookApprovals(out io.Writer) error {
	file, err := config.LoadFile(app.dir)
	if err != nil {
		return err
	}
	if len(file.Profiles) == 0 {
		return errors.New("no profile is set up here")
	}
	var selected []string
	for _, p := range file.Profiles {
		if p != nil {
			selected = append(selected, p.Harnesses...)
		}
	}
	steps, err := app.globalMode().TrustSteps(selected)
	for _, step := range steps {
		if _, err := fmt.Fprintf(out, "  ! %s\n", step); err != nil {
			return err
		}
	}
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
	defer selfupdate.SayApprovals(ctx, app.stateDir, app.dir, app.version, func() error { return app.printHookApprovals(out) })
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

func (app *App) refreshOnRelayStart(ctx context.Context, log *daemon.Log) {
	if selfupdate.OptedOut(os.Getenv) {
		return
	}
	r := app.refresher()
	r.Background, r.RelayService, r.Migrate = true, nil, nil
	up, err := r.AfterUpgrade(ctx)
	if len(up.Changed) > 0 {
		log.Printf("terma %s refreshed %d file(s) an earlier version installed", app.version, len(up.Changed))
	}
	for _, ro := range up.ReadOnly {
		log.Printf("terma %s could not refresh %s: it is read-only; the next terma command says how to fix it", app.version, ro.Path)
	}
	if err != nil {
		log.Printf("terma %s could not refresh what an earlier version installed (%v); the next terma command retries", app.version, err)
	}
}
