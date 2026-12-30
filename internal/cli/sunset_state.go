package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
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
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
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

// relayOwn reports whether the relay, or a hook that claimed a session, wrote the file at path in
// the relay's directory, and relayDir whether either does in a folder there.
func (app *App) relayOwn(path string) bool {
	dir := claim.Dir(app.stateDir)
	rest, queued := strings.CutPrefix(path, relay.OutboxDir+"/")
	return relayFiles(path) || claim.OwnFile(dir, path) || queued && relay.OutboxFile(filepath.Join(dir, relay.OutboxDir), rest)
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
// looks only in the folders dirs names, which it returns too, parents first. A link is nothing
// 0.3.x wrote, whatever its name.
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
		case d.Type().IsRegular() && (files(rel) || !strings.Contains(rel, "/") && config.TempFile(rel)):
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

// clearRelayState removes what the relay kept, except its lock, which the caller holds, and its
// supervisor's, which goes once the service has.
func (app *App) clearRelayState() (removed bool, err error) {
	return app.removeOwn(claim.DirName, func(path string) bool { return path != service.SuperviseLock && app.relayOwn(path) }, relayDir)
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
// leaves the relay's lock, or 0.3.3's own teardown, which leaves the token aside. The spool, which
// a mere `terma status` makes, and an update's own record say only that some terma ran.
func (app *App) hasSetup() bool { return app.hasRelay() || app.anyExists(daemon.RetiredTokenFile) }

// hasLeftovers reports whether there is anything cleanup removes: one that failed partway
// leaves some, and so does a 0.3.3 that ran since. What agentFiles finds counts unless the last
// cleanup went over it: that one can have run without the variable that says where an agent is.
func (app *App) hasLeftovers() bool {
	relay, _, _ := app.ownEntries(claim.DirName, app.relayOwn, relayDir)
	events, _, _ := app.ownEntries(spool.Dir, spoolFiles, noDirs)
	settled := selfupdate.Settled(app.stateDir)
	return len(relay)+len(events) > 0 ||
		slices.ContainsFunc(app.agentFiles(), func(path string) bool { return !slices.Contains(settled, path) })
}

// agentFiles are the agents' files, as far as this environment and setup's records say where they
// are, that hold the token of the relay cleanup stopped or hooks that call this terma.
func (app *App) agentFiles() []string {
	files, _ := app.globalMode(app.agents).HookFiles()
	token, err := daemon.RetiredToken(app.stateDir)
	if err != nil || token == "" {
		return files
	}
	for _, e := range app.agents.With[agents.RelayExporter]() {
		ours, _ := e.RelayFiles(token)
		files = append(files, ours...)
	}
	return files
}

// sayLeft names the folders of the state directory among names that still hold something other
// than the relay's locks.
func (app *App) sayLeft(out io.Writer, names ...string) {
	for _, name := range names {
		dir, entries, _ := app.readState(name)
		if slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() != daemon.LockFile && e.Name() != service.SuperviseLock }) {
			fmt.Fprintf(out, "Left the rest of %s: nothing shows that terma 0.3.x wrote it.\n", output.TildePath(dir))
		}
	}
}
