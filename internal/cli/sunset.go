package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const sunsetSummary = "terma 0.3.x (team orgs) is deprecated and telemetry is disabled"

// upgradeCommand returns the command that upgrades this installation from 0.3.x to the
// latest terma CLI for personal orgs.
func upgradeCommand(exe, version, goos string) string {
	if m, ok := selfupdate.ManagedBy(exe, version); ok {
		switch m.Name {
		case "Homebrew":
			return m.Command
		case "npm":
			if m.Project != "" {
				return "npm install @miradorlabs/terma@latest"
			}
			return "npm install -g @miradorlabs/terma@latest"
		}
	}
	if goos == "windows" {
		return "irm https://terma.ai/install.ps1 | iex"
	}
	return "curl -fsSL https://terma.ai/install.sh | bash"
}

func (app *App) upgradeCmd() string {
	exe, _ := os.Executable()
	return upgradeCommand(exe, app.version, runtime.GOOS)
}

func (app *App) sunsetFix() string {
	return fmt.Sprintf("upgrade to the latest terma CLI for personal orgs: `%s`, then run `terma setup`", app.upgradeCmd())
}

func (app *App) sunsetMessage() string {
	return sunsetSummary + "; " + app.sunsetFix()
}

func (app *App) sunsetError() error {
	return errors.New(app.sunsetMessage())
}

func (app *App) renderSunsetDoctor(out io.Writer) {
	version := app.version
	if version == "" {
		version = "0.3.x"
	}
	printContext(out, []doctor.Row{
		{Label: "Version", Value: version + " (deprecated — team orgs are sunset)"},
	})
	check := doctor.Check{
		Key:    doctor.KeyBinary,
		Name:   "terma CLI",
		Status: doctor.Fail,
		Detail: sunsetSummary,
		Fix:    app.sunsetFix(),
	}
	doctor.RenderCheck(out, check, doctor.NameWidth)
	doctor.RenderSummary(out, doctor.Build([]doctor.Check{check}))
}

// sunsetCleanup stops any lingering 0.3.x relay and service first, unconfigures relay
// exporters while the relay token is still on disk, clears queued local telemetry, and
// retires the relay token and state once exporters succeed. The refreshed marker is saved
// only when every step succeeds so transient failures retry on the next command.
func (app *App) sunsetCleanup(ctx context.Context) error {
	if app.stateDir == "" {
		return nil
	}
	var errs []error

	// Stop the background service and any running relay before retiring the token so an
	// older relay does not observe a missing token and respawn before shutdown.
	if app.removeRelayService != nil && service.Supported() {
		if _, err := app.removeRelayService(ctx, app.stateDir); err != nil {
			errs = append(errs, err)
		}
	}
	dir := claim.Dir(app.stateDir)
	if _, err := os.Stat(dir); err == nil {
		daemon.Stop(dir)
	}

	// Unconfigure exporters while the relay token is still readable: some agents identify
	// terma's settings by the token in the exporter URL.
	var exporterErrs []error
	if app.agents != nil {
		token, _ := daemon.Token(app.stateDir)
		for _, e := range app.agents.With[agents.RelayExporter]() {
			if _, err := e.UnconfigureRelay(ctx, token); err != nil {
				exporterErrs = append(exporterErrs, fmt.Errorf("%s: stop sending to the relay: %w", e.DisplayName(), err))
			}
		}
	}
	errs = append(errs, exporterErrs...)

	if err := os.RemoveAll(filepath.Join(app.stateDir, spool.Dir)); err != nil {
		errs = append(errs, err)
	}

	// Keep the token on disk if any exporter failed so a retry still matches its entries.
	if len(exporterErrs) == 0 {
		if err := daemon.DiscardRetiredToken(app.stateDir); err != nil {
			errs = append(errs, err)
		}
		if err := daemon.RetireToken(app.stateDir, "", ""); err != nil {
			errs = append(errs, err)
		}
		if _, err := os.Stat(dir); err == nil {
			if err := os.RemoveAll(dir); err != nil {
				errs = append(errs, err)
			}
		}
	}

	if len(errs) == 0 {
		if err := selfupdate.SaveRefreshed(app.stateDir, app.version); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
