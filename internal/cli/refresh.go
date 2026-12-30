package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

// runRefresh is `terma update --refresh`, which a 0.3.3 relay runs once it has installed this
// release: it undoes setup (undoSetup). The relay's service lacks what a shell exports, such as
// where an agent keeps its files, so this is not recorded as done: the first command in a
// terminal goes over it.
func (app *App) runRefresh(ctx context.Context, out io.Writer) error {
	out = style.Highlight(out)
	err := app.undoSetup(ctx, out, true, nil)
	if errors.Is(err, errStoppedLeftover) || errors.Is(err, errNotSetUp) {
		fmt.Fprintf(out, "terma: %v\n", err) // what a refresh is for is done
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Stopped terma 0.3.x telemetry (%s).\n", app.sunsetFix())
	return nil
}

// refreshAfterUpgrade undoes setup once after any other upgrade, and again until it succeeds.
func (app *App) refreshAfterUpgrade(ctx context.Context, stderr io.Writer) {
	if !selfupdate.IsRelease(app.version) || app.stateDir == "" {
		return
	}
	if !selfupdate.NeedsRefresh(app.stateDir, app.version) && !app.hasLeftovers() {
		return
	}
	err := app.undoSetup(ctx, stderr, true, app.saveRefreshed)
	switch {
	case err == nil || errors.Is(err, errNotSetUp):
	case errors.Is(err, errNewerState):
		fmt.Fprintf(stderr, "terma: %v\n", err)
	default:
		fmt.Fprintf(stderr, "terma: sunset cleanup incomplete, the next command tries again: %v\n", err)
	}
}

// saveRefreshed records the cleanup as done, with the settings it left although they hold the
// relay's token, which it has named.
func (app *App) saveRefreshed() error {
	return selfupdate.SaveRefreshed(app.stateDir, app.version, app.tokenFiles()...)
}
