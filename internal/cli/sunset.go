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
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/spool"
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
	return fmt.Sprintf("upgrade to the latest terma CLI for personal orgs: `%s`, then run `terma setup`; or run `terma teardown` to only undo this setup", app.upgradeCmd())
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
	for _, name := range []string{claim.DirName, "update"} {
		path := filepath.Join(app.stateDir, name)
		if info, err := os.Lstat(path); err == nil && !info.IsDir() && app.hasSetup() {
			return fmt.Errorf("%s is a link, and 0.3.x terma changes nothing through one: put the folder itself there, then try again", path)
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

// TERMA_STATE_DIR and TERMA_CONFIG_DIR can name a folder that holds more than terma's files,
// so only the names 0.3.x writes are removed, and only where it was set up.
var (
	// relayFiles are the files in the relay's directory, except its lock, which outlives them.
	relayFiles = named("token", "supervisor.lock", "daemon.log", "activity.log", "activity.log.1",
		daemon.AddrFile, daemon.StatsFile, daemon.PrevStatsFile, daemon.ErrorFile, daemon.StopFile, daemon.ReplaceFile,
		daemon.FollowLockFile, daemon.ServiceWaitFile, daemon.NoServiceFile, daemon.EnvFile, daemon.RunFile)
	relayDirs  = named("claims", "outbox")
	spoolFiles = named("events.jsonl", "retry.json", "next-attempt", "last-flush", "flush.lock", "delivery.lock")
	noDirs     = func(string) bool { return false }

	// tempFile is what config's atomic writes name a temporary file (os.CreateTemp).
	tempFile = regexp.MustCompile("^" + regexp.QuoteMeta(config.TempPrefix) + "[0-9]+$").MatchString
)

func named(names ...string) func(string) bool {
	return func(name string) bool { return slices.Contains(names, name) }
}

// readState lists the directory at the slash-separated name in the state directory: nothing
// where it, or one above it, is a link, since what a link points at is not terma's.
func (app *App) readState(name string) (dir string, entries []os.DirEntry, err error) {
	dir = app.stateDir
	for part := range strings.SplitSeq(filepath.ToSlash(name), "/") {
		dir = filepath.Join(dir, part)
		if info, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
			return dir, nil, nil
		} else if err != nil {
			return dir, nil, err
		}
	}
	entries, err = os.ReadDir(dir)
	return dir, entries, err
}

// ownEntries are the paths in the state directory's name that are terma's: files that files
// names, directories that dirs names, and regular files an interrupted write left. A link at
// any of those names is one itself, never what it points at.
func (app *App) ownEntries(name string, files, dirs func(name string) bool) ([]string, error) {
	dir, entries, err := app.readState(name)
	if err != nil {
		return nil, err
	}
	var own []string
	for _, e := range entries {
		name := e.Name()
		if dirs(name) || !e.IsDir() && files(name) || e.Type().IsRegular() && tempFile(name) {
			own = append(own, filepath.Join(dir, name))
		}
	}
	return own, nil
}

// removeOwn removes ownEntries, a directory of terma's with all it holds and anything else
// alone, then the directory they were in once it is empty.
func (app *App) removeOwn(name string, files, dirs func(name string) bool) (removed bool, err error) {
	own, err := app.ownEntries(name, files, dirs)
	errs := []error{err}
	for _, path := range own {
		remove := os.Remove
		if dirs(filepath.Base(path)) {
			remove = os.RemoveAll
		}
		if err := remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	app.removeEmpty(name)
	return len(own) > 0, errors.Join(errs...)
}

// removeEmpty removes the state directory's name if it is an empty directory.
func (app *App) removeEmpty(name string) {
	if dir, entries, err := app.readState(name); err == nil && len(entries) == 0 {
		removeEmptyDir(dir)
	}
}

// removeEmptyDir removes the directory at path unless it holds anything or is a link.
func removeEmptyDir(path string) {
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		_ = os.Remove(path)
	}
}

// clearRelayState removes what the relay kept, except its lock, which the caller holds.
func (app *App) clearRelayState() (removed bool, err error) {
	return app.removeOwn(claim.DirName, relayFiles, relayDirs)
}

// clearSpool removes the events that waited to be sent.
func (app *App) clearSpool() error {
	_, err := app.removeOwn(spool.Dir, spoolFiles, noDirs)
	return err
}

// anyExists reports whether the state directory has any of the slash-separated paths; one it
// may not look at counts, so what fails on it says so.
func (app *App) anyExists(paths ...string) bool {
	return slices.ContainsFunc(paths, func(path string) bool {
		_, err := os.Lstat(filepath.Join(app.stateDir, filepath.FromSlash(path)))
		return err == nil || errors.Is(err, os.ErrPermission)
	})
}

// hasRelay reports whether a relay was set up here: setup writes its token, and every relay
// leaves its lock.
func (app *App) hasRelay() bool {
	return app.anyExists("relay/token", "relay/"+daemon.LockFile)
}

// hasSetup reports whether 0.3.x, or this cleanup after it, wrote in the state directory.
func (app *App) hasSetup() bool {
	return app.hasRelay() || app.anyExists("spool/flush.lock", daemon.RetiredTokenFile, "update/refreshed.json")
}

// hasLeftovers reports whether there is anything cleanup removes: one that failed partway
// leaves some, and so does a 0.3.3 that ran since.
func (app *App) hasLeftovers() bool {
	relay, _ := app.ownEntries(claim.DirName, relayFiles, relayDirs)
	events, _ := app.ownEntries(spool.Dir, spoolFiles, noDirs)
	return len(relay)+len(events) > 0
}

// sunsetCleanup stops the relay, its service and what waited to be sent. It leaves the
// agents' settings alone: they send to a relay that is gone, and only an explicit teardown,
// or the setup of a newer terma, changes another tool's files.
func (app *App) sunsetCleanup(ctx context.Context) error {
	if app.stateDir == "" {
		return nil
	}
	if err := app.checkLegacyState(); err != nil {
		return app.stopLeftoverRelay(err)
	}
	if !app.hasSetup() {
		return nil
	}
	return app.withStoppedRelay(app.checkLegacyState, func() error {
		// An earlier cleanup may have recorded this version: until this one is done, retry it.
		errs := []error{selfupdate.ForgetRefreshed(app.stateDir)}
		if app.removeRelayService != nil && service.Supported() {
			if _, err := app.removeRelayService(ctx, app.stateDir); err != nil {
				errs = append(errs, fmt.Errorf("remove the relay service: %w", err))
			}
		}
		errs = append(errs, app.clearSpool())
		if claim.Enabled(app.stateDir) {
			return errors.Join(errs...) // the token could not be set aside: keep it, and retry
		}
		_, err := app.clearRelayState()
		if err := errors.Join(append(errs, err)...); err != nil {
			return err
		}
		return selfupdate.SaveRefreshed(app.stateDir, app.version)
	})
}
