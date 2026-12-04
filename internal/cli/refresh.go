package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/refresh"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

func (app *App) refresher() refresh.Refresher {
	return refresh.Refresher{ConfigDir: app.dir, StateDir: app.stateDir, Getenv: os.Getenv, Agents: app.agents, Version: app.version, RelayService: app.refreshRelayService, Migrate: app.migrateServerKeyRouting}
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
