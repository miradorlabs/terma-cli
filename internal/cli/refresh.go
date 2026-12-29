package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

// runRefresh is `terma update --refresh`: stops any lingering 0.3.x relay, removes its
// service, unconfigures exporters, retires its token, and clears queued local telemetry.
func (app *App) runRefresh(ctx context.Context, out io.Writer) error {
	out = style.Highlight(out)
	if err := app.sunsetCleanup(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "Stopped terma 0.3.x telemetry (%s).\n", app.sunsetFix())
	return nil
}

// refreshAfterUpgrade cleans up any lingering 0.3.x relay once per release when this
// binary was installed without running `terma update --refresh`.
func (app *App) refreshAfterUpgrade(ctx context.Context) {
	if !selfupdate.NeedsRefresh(app.stateDir, app.version) {
		return
	}
	if err := app.sunsetCleanup(ctx); err != nil && os.Getenv("TERMA_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "terma: sunset cleanup: %v\n", err)
	}
}
