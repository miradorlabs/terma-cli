package cli

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

// TERMA_STATE_DIR and TERMA_CONFIG_DIR can name a folder that holds more than terma's files,
// so only the names 0.3.x writes are removed, and only where it was set up.
var (
	// relayFiles are the files in the relay's directory, except its lock, which outlives them.
	relayFiles = named("token", "supervisor.lock", "daemon.log", "activity.log", "activity.log.1",
		daemon.AddrFile, daemon.StatsFile, daemon.PrevStatsFile, daemon.ErrorFile, daemon.StopFile, daemon.ReplaceFile,
		daemon.FollowLockFile, daemon.ServiceWaitFile, daemon.NoServiceFile, daemon.EnvFile, daemon.RunFile)
	spoolFiles = named("events.jsonl", "retry.json", "next-attempt", "last-flush", "flush.lock", "delivery.lock")
	noDirs     = func(string) bool { return false }
)

// relayOwn reports whether the relay, or a hook that claimed a session, writes a file at path in
// the relay's directory, and relayDir whether either does in a folder there.
func relayOwn(path string) bool {
	rest, queued := strings.CutPrefix(path, relay.OutboxDir+"/")
	if claim.OwnFolder(path) || path == relay.OutboxDir {
		return true // no folder itself, so a link in its place
	}
	return relayFiles(path) || claim.OwnFile(path) || queued && relay.OutboxFile(rest)
}

func relayDir(path string) bool {
	rest, queued := strings.CutPrefix(path, relay.OutboxDir+"/")
	return claim.OwnFolder(path) || path == relay.OutboxDir || queued && relay.OutboxFolder(rest)
}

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

// ownEntries are the files under the state directory's name that are terma's: those files
// names, by their slash-separated path in it, and at its top what an interrupted write left. It
// looks only in the folders dirs names, which it returns too, parents first. A link is itself
// at any of those names, never what it points at.
func (app *App) ownEntries(name string, files, dirs func(path string) bool) (own, folders []string, err error) {
	root, _, err := app.readState(name)
	if err != nil {
		return nil, nil, err
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return nil, nil, nil
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) || path == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if err := cmp.Or(err, relErr); err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir() && !dirs(rel):
			return filepath.SkipDir
		case d.IsDir():
			folders = append(folders, path)
		case files(rel), d.Type().IsRegular() && !strings.Contains(rel, "/") && config.TempFile(rel):
			own = append(own, path)
		}
		return nil
	})
	return own, folders, err
}

// removeOwn removes the files of ownEntries, then the folders they were in that are empty.
func (app *App) removeOwn(name string, files, dirs func(path string) bool) (removed bool, err error) {
	own, folders, err := app.ownEntries(name, files, dirs)
	errs := []error{err}
	for _, path := range own {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	for _, path := range slices.Backward(folders) {
		removeEmptyDir(path)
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
	return app.removeOwn(claim.DirName, relayOwn, relayDir)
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

// hasSetup reports whether 0.3.x was set up in the state directory, also after a cleanup, which
// leaves the relay's lock. An update's own record says only that some terma ran.
func (app *App) hasSetup() bool {
	return app.hasRelay() || app.anyExists("spool/flush.lock", daemon.RetiredTokenFile)
}

// hasLeftovers reports whether there is anything cleanup removes: one that failed partway
// leaves some, and so does a 0.3.3 that ran since. An agent's settings that hold the relay's
// token count unless the last cleanup went over them: it can have run without the variable that
// says where that agent keeps them.
func (app *App) hasLeftovers() bool {
	relay, _, _ := app.ownEntries(claim.DirName, relayOwn, relayDir)
	events, _, _ := app.ownEntries(spool.Dir, spoolFiles, noDirs)
	settled := selfupdate.Settled(app.stateDir)
	return len(relay)+len(events) > 0 ||
		slices.ContainsFunc(app.tokenFiles(), func(path string) bool { return !slices.Contains(settled, path) })
}

// tokenFiles are the agents' settings, as far as this environment and setup's records say where
// they are, that hold the token of the relay cleanup stopped.
func (app *App) tokenFiles() []string {
	token, err := daemon.RetiredToken(app.stateDir)
	if err != nil || token == "" {
		return nil
	}
	var files []string
	for _, e := range app.agents.With[agents.RelayExporter]() {
		ours, _ := e.RelayFiles(token)
		files = append(files, ours...)
	}
	return files
}
