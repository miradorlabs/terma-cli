package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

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

// sunsetCleanup stops any lingering 0.3.x relay, removes its background service, retires
// its token, and clears queued local telemetry without touching the network.
func (app *App) sunsetCleanup(ctx context.Context) error {
	if app.stateDir == "" {
		return nil
	}
	var errs []error
	if err := daemon.DiscardRetiredToken(app.stateDir); err != nil {
		errs = append(errs, err)
	}
	if err := daemon.RetireToken(app.stateDir, "", ""); err != nil {
		errs = append(errs, err)
	}
	if realTerma() && service.Supported() {
		if _, err := daemon.RemoveService(ctx, app.stateDir); err != nil {
			errs = append(errs, err)
		}
	}
	dir := claim.Dir(app.stateDir)
	if _, err := os.Stat(dir); err == nil {
		daemon.Stop(dir)
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
		}
	}
	if err := os.RemoveAll(filepath.Join(app.stateDir, spool.Dir)); err != nil {
		errs = append(errs, err)
	}
	if err := selfupdate.SaveRefreshed(app.stateDir, app.version); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// realTerma is false for a test binary, which must not touch the machine's relay service.
func realTerma() bool { return !testing.Testing() }
