package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

// runRefresh is `terma update --refresh`, which a 0.3.3 relay runs once it has installed this
// release: it stops that relay for good (sunsetCleanup).
func (app *App) runRefresh(ctx context.Context, out io.Writer) error {
	out = style.Highlight(out)
	err := app.sunsetCleanup(ctx)
	if errors.Is(err, errStoppedLeftover) {
		fmt.Fprintf(out, "terma: %v\n", err) // what a refresh is for is done
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Stopped terma 0.3.x telemetry (%s).\n", app.sunsetFix())
	return nil
}

func (app *App) refreshAfterUpgrade(ctx context.Context, stderr io.Writer) {
	if !selfupdate.IsRelease(app.version) || app.stateDir == "" {
		return
	}
	if !selfupdate.NeedsRefresh(app.stateDir, app.version) && !claim.Enabled(app.stateDir) {
		return
	}
	err := app.sunsetCleanup(ctx)
	switch {
	case errors.Is(err, errNewerState):
		fmt.Fprintf(stderr, "terma: %v\n", err)
	case err != nil:
		fmt.Fprintf(stderr, "terma: sunset cleanup incomplete: %v\n", err)
	}
}
