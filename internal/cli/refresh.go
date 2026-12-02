package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/refresh"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

func (app *App) refresher() refresh.Refresher {
	return refresh.Refresher{StateDir: app.stateDir, Agents: app.agents, Version: app.version, RelayService: app.refreshRelayService, Migrate: app.migrateServerKeyRouting}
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

func printReadOnlyRefresh(out io.Writer, readOnly []error) {
	for _, err := range readOnly {
		path := err.Error()
		if ro, ok := err.(*config.ReadOnlyError); ok {
			path = ro.Path
		}
		fmt.Fprintf(out, "  ! left %s as it is: it is read-only. Update it in your config manager, or make it writable and rerun `terma setup`.\n", output.TildePath(path))
	}
}

func (app *App) refreshAfterUpgrade(ctx context.Context, out io.Writer) {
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
