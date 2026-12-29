package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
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

func (app *App) refreshAfterUpgrade(ctx context.Context, stderr io.Writer) {
	if !selfupdate.IsRelease(app.version) || app.stateDir == "" {
		return
	}
	if !selfupdate.NeedsRefresh(app.stateDir, app.version) {
		path := claim.TokenPath(app.stateDir)
		_, active := os.Lstat(path)
		_, pending := os.Lstat(path + ".sunset")
		if os.IsNotExist(active) && os.IsNotExist(pending) {
			return
		}
	}
	if err := app.sunsetCleanup(ctx); err != nil {
		fmt.Fprintf(stderr, "terma: sunset cleanup incomplete: %v\n", err)
	}
}
