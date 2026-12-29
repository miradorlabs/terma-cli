package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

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

func (app *App) checkLegacyState() error {
	// Personal-org releases share these directories but mark their state at setup.
	if _, err := os.Lstat(filepath.Join(app.stateDir, "format")); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return errors.New("leaving newer terma state untouched; use the latest terma CLI")
	}
	return nil
}

func (app *App) exporterToken() (string, error) {
	path := claim.TokenPath(app.stateDir)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		data, err = os.ReadFile(path + ".sunset")
	}
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("empty relay token: cannot identify exporter settings")
	}
	return token, nil
}

func (app *App) sunsetCleanup(ctx context.Context) error {
	if app.stateDir == "" {
		return nil
	}
	if err := app.checkLegacyState(); err != nil {
		return err
	}
	var errs []error

	// A 0.3.3 relay sends an exit heartbeat if its active token still exists at
	// shutdown. Keep it under a different name until exporter cleanup succeeds.
	path := claim.TokenPath(app.stateDir)
	if err := os.Rename(path, path+".sunset"); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	if app.removeRelayService != nil && service.Supported() {
		if _, err := app.removeRelayService(ctx, app.stateDir); err != nil {
			errs = append(errs, err)
		}
	}
	dir := claim.Dir(app.stateDir)
	if _, err := os.Stat(dir); err == nil {
		daemon.Stop(dir)
		if daemon.Running(dir) {
			return errors.New("the relay is still running; retry once it stops")
		}
	}

	token, err := app.exporterToken()
	if err != nil {
		errs = append(errs, err)
	} else if token != "" && app.agents != nil {
		for _, e := range app.agents.With[agents.RelayExporter]() {
			if _, err := e.UnconfigureRelay(ctx, token); err != nil {
				errs = append(errs, fmt.Errorf("%s: stop sending to the relay: %w", e.DisplayName(), err))
			}
		}
	}

	if err := os.RemoveAll(filepath.Join(app.stateDir, spool.Dir)); err != nil {
		errs = append(errs, err)
	}
	if err := daemon.DiscardRetiredToken(app.stateDir); err != nil {
		errs = append(errs, err)
	}
	if len(errs) != 0 {
		return errors.Join(errs...)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return selfupdate.SaveRefreshed(app.stateDir, app.version)
}
