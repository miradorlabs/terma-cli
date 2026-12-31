package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

const sunsetSummary = "terma 0.3.x (team orgs) is deprecated and telemetry is disabled"

// upgradeCommand returns the command that upgrades this installation from 0.3.x to the
// latest terma CLI for personal orgs, in place: a second copy elsewhere could leave this one
// first on PATH.
func upgradeCommand(exe, version, goos string) string {
	if m, ok := selfupdate.ManagedBy(exe, version); ok {
		switch m.Name {
		case "Homebrew":
			return m.Command
		case "npm":
			if m.Project != "" {
				return "npm install --prefix " + quoteArg(m.Project, goos) + " @miradorlabs/terma@latest"
			}
			// npm's current prefix may be another than the one this copy is in.
			if prefix, _, ok := strings.Cut(m.Terma, "/lib/node_modules/@miradorlabs/terma/"); ok {
				return "npm install -g --prefix " + quoteArg(prefix, goos) + " @miradorlabs/terma@latest"
			}
			return "npm install -g @miradorlabs/terma@latest"
		}
	}
	// The installers put terma in TERMA_INSTALL_DIR, else in a directory of this user's own:
	// this copy's directory goes unnamed only when that is where they would put it.
	custom := os.Getenv("TERMA_INSTALL_DIR") != ""
	// A release this shell pins would be installed again.
	pinned := os.Getenv("TERMA_VERSION") != ""
	if goos == "windows" {
		slashed := windowsPath(exe)
		install := "irm https://terma.ai/install.ps1 | iex"
		if pinned {
			install = "$env:TERMA_VERSION = $null; " + install
		}
		dir, ok := strings.CutSuffix(slashed, "/terma.exe")
		if !ok || !custom && dir == windowsPath(os.Getenv("LOCALAPPDATA"))+"/programs/terma" {
			return install
		}
		dir = exe[:len(exe)-len("/terma.exe")]
		if strings.HasSuffix(dir, ":") {
			dir += `\` // the drive's root: without it, the drive's current directory
		}
		return "$env:TERMA_INSTALL_DIR = " + quoteArg(dir, goos) + "; " + install
	}
	install := "curl -fsSL https://terma.ai/install.sh | "
	if pinned {
		install += "TERMA_VERSION= "
	}
	if dir, ok := strings.CutSuffix(exe, "/terma"); ok && (custom || dir != filepath.Clean(os.Getenv("HOME"))+"/.local/bin") {
		install += "TERMA_INSTALL_DIR=" + quoteArg(dir, goos) + " "
	}
	return install + "bash"
}

// windowsPath is path in the one form Windows paths are compared in.
func windowsPath(path string) string {
	return strings.ToLower(strings.ReplaceAll(path, `\`, "/"))
}

// quoteArg single-quotes s for the shell a command is pasted into: PowerShell on Windows.
func quoteArg(s, goos string) string {
	if goos == "windows" {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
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

// errNewerState means the machine belongs to a personal-org terma (0.4 and later), which
// shares 0.3.x's directories.
var errNewerState = errors.New("this machine is set up with a newer terma, which this 0.3.x binary leaves untouched; use the latest terma CLI, whose `terma teardown` undoes the setup")

// errStoppedLeftover is errNewerState once stopLeftoverRelay has stopped a 0.3.x relay.
var errStoppedLeftover = fmt.Errorf("stopped the 0.3.x relay that still ran here; %w", errNewerState)

// stopLeftoverRelay stops the 0.3.x relay that runs beside a newer terma's state, as after a
// 0.3.x setup over a 0.4 one, and nothing else: the files there may be either's. refused is
// why the caller changes nothing, returned as it is when no such relay runs.
func (app *App) stopLeftoverRelay(refused error) error {
	dir := claim.Dir(app.stateDir)
	if !errors.Is(refused, errNewerState) || daemon.LegacyPID(dir) == 0 {
		return refused
	}
	daemon.Stop(dir)
	if pid := daemon.LegacyPID(dir); pid != 0 {
		return fmt.Errorf("the 0.3.x relay is still running: stop its process (pid %d), then try again; %w", pid, refused)
	}
	return errStoppedLeftover
}

// checkLegacyState refuses state a personal-org terma owns: one that is set up marks it, and
// one that was torn down leaves its retired relay token, which names an account.
func (app *App) checkLegacyState() error {
	// What a link points at can be another setup's, which the marks below would not say.
	for _, path := range []string{claim.Dir(app.stateDir), filepath.Join(app.stateDir, "update"),
		filepath.Join(app.dir, config.SetupDir), harness.HelpersDir(app.dir)} {
		if info, err := os.Lstat(path); err == nil && !info.IsDir() && app.hasSetup() {
			return fmt.Errorf("%s is a link, and 0.3.x terma changes nothing through one: put the folder itself there, then try again", path)
		}
	}
	// A token read through a link would prove another setup's settings to be this one's.
	for _, path := range []string{claim.TokenPath(app.stateDir), filepath.Join(app.stateDir, daemon.RetiredTokenFile)} {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a link, so the relay token there can be another setup's: remove the link, then try again", path)
		}
	}
	for _, path := range []string{filepath.Join(claim.Dir(app.stateDir), daemon.RunFile), selfupdate.RefreshedPath(app.stateDir)} {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 && app.hasSetup() {
			return fmt.Errorf("%s is a link, which terma 0.3.x never makes there: remove the link, then try again", path)
		}
	}
	// A 0.4 server-key setup lets go of the lock with routing written and format not yet.
	for _, name := range []string{"format", "routing"} {
		if _, err := os.Lstat(filepath.Join(app.stateDir, name)); err == nil {
			return errNewerState
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if newer, err := jsonHas(filepath.Join(app.stateDir, daemon.RetiredTokenFile), "account"); newer || err != nil {
		return cmp.Or(err, errNewerState)
	}
	return nil
}

// checkLegacyConfig is checkLegacyState for a command that writes config.json, whose newer
// profile fields a 0.3.x write would drop.
func (app *App) checkLegacyConfig() error {
	if err := app.checkLegacyState(); err != nil {
		return err
	}
	data, err := os.ReadFile(config.Path(app.dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var file struct {
		Profiles map[string]map[string]json.RawMessage `json:"profiles"`
	}
	if json.Unmarshal(data, &file) != nil {
		return nil // the write itself reports a file it cannot parse
	}
	for _, profile := range file.Profiles {
		for _, key := range []string{"account", "project", "project_name", "server_key_generation"} {
			if _, ok := profile[key]; ok {
				return errNewerState
			}
		}
	}
	return nil
}

// jsonHas reports whether the JSON object at path has key; a missing or malformed file has none.
func jsonHas(path, key string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil {
		return false, nil
	}
	_, ok := doc[key]
	return ok, nil
}

// relayLockWait is how long the relay's lock may take to come free once the relay was told
// to stop; other holders only probe it.
const relayLockWait = 2 * time.Second

// withStoppedRelay stops a 0.3.x relay and runs fn holding its lock, the one a newer setup
// takes before it replaces this state, so neither changes it under the other. Any trace of a
// 0.3.x setup is reason to take it, and to create it where the relay's directory went; a
// caller that finds none changes nothing. check, which the caller has just made, is made
// again once the lock is held. Only then is the token set aside, which keeps a relay from
// starting again: until then it can be a newer setup's.
func (app *App) withStoppedRelay(check, fn func() error) error {
	dir := claim.Dir(app.stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lockPath := filepath.Join(dir, daemon.LockFile)
	unlock, err := flock.TryLock(lockPath)
	// Another 0.3.x relay, such as the service's, can wait behind the one that stops.
	for asked, pid := -1, 0; flock.IsBusy(err) || errors.Is(err, context.DeadlineExceeded); asked = pid {
		if pid = daemon.LegacyPID(dir); pid == asked {
			if err := check(); err != nil {
				return err
			}
			holder := "another terma is using the relay's files: try again once it is done"
			if pid != 0 {
				holder = fmt.Sprintf("the 0.3.x relay is still running: stop its process (pid %d), then try again", pid)
			}
			return fmt.Errorf("%s (%w)", holder, err)
		}
		daemon.Stop(dir)
		ctx, cancel := context.WithTimeout(context.Background(), relayLockWait)
		unlock, err = flock.Lock(ctx, lockPath)
		cancel()
	}
	if err != nil {
		return err
	}
	defer unlock()
	// A newer setup may have replaced this state before the lock was had.
	if err := check(); err != nil {
		return err
	}
	// Under the lock no relay runs, so the record of the last one names no process to signal.
	asideErr := app.setTokenAside()
	if err := os.Remove(filepath.Join(dir, daemon.RunFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(asideErr, err)
	}
	return errors.Join(asideErr, fn())
}

// setTokenAside keeps the relay's token where teardown, and a newer terma's setup, look for
// it to recognise the agent settings that present it.
func (app *App) setTokenAside() error {
	org, authURL := "", ""
	if cfg, err := app.loadConfig(); err == nil {
		org, authURL = daemon.Identity(cfg)
	}
	if err := daemon.RetireToken(app.stateDir, org, authURL); err != nil {
		return fmt.Errorf("the 0.3.x relay is not disabled yet: make %s and %s writable, then try again (%w)", app.stateDir, claim.Dir(app.stateDir), err)
	}
	return nil
}
