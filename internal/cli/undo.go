package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

// undoExporters takes the relay out of the agents' exporter settings, all that can be, and
// returns those of all whose other settings of terma's go too. Those name no setup, and another
// one may share this home: they stay with an exporter that was left or could not be undone,
// where setup's own record has other agents only, and, once any exporter was left, with every
// agent whose own was not undone. deselected are those that stay only because setup's record
// has others: an earlier setup may have had them.
func (app *App) undoExporters(ctx context.Context, out io.Writer, all *agents.Registry, token string) (rest, deselected *agents.Registry, err error) {
	var chosen []string
	if file, err := config.LoadFile(app.dir); err == nil {
		for _, p := range file.Profiles {
			chosen = append(chosen, p.Harnesses...)
		}
	}
	keep, unchosen := map[string]bool{}, map[string]bool{}
	for _, a := range all.All() {
		unchosen[a.Name()] = len(chosen) > 0 && !slices.ContainsFunc(agents.Selections(a), func(s string) bool { return slices.Contains(chosen, s) })
	}
	var errs []error
	undone, anyLeft := map[string]bool{}, false
	for _, e := range all.With[agents.RelayExporter]() {
		result, err := e.UnconfigureRelay(ctx, token)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: stop sending to the relay: %w", e.DisplayName(), err))
			keep[e.Name()] = true
			continue
		}
		if len(result.Paths) > 0 {
			paths := make([]string, 0, len(result.Paths))
			for _, path := range result.Paths {
				paths = append(paths, output.TildePath(path))
			}
			fmt.Fprintf(out, "%s no longer sends to the local relay (%s).\n", e.DisplayName(), strings.Join(paths, ", "))
			undone[e.Name()], unchosen[e.Name()] = true, false
		}
		for _, note := range result.Notes {
			fmt.Fprintln(out, note)
		}
		if result.Left {
			anyLeft, keep[e.Name()] = true, true
		}
	}
	_, theirs := app.globalMode(all).HookFiles()
	for _, h := range theirs {
		// Its token shows setup ran for this agent last, from wherever terma was then.
		if undone[h.Agent.Name()] {
			continue
		}
		keep[h.Agent.Name()] = true
		fmt.Fprintf(out, "Left %s's hooks (%s): they run another terma, %s, whose own `terma teardown` removes them.\n",
			h.Agent.DisplayName(), output.TildePath(h.Path), output.TildePath(h.Terma))
	}
	if len(undone) > 0 {
		fmt.Fprintln(out, "Restart agent sessions that are already open: until then they keep trying to send to the relay.")
	}
	if anyLeft {
		for _, a := range all.All() {
			keep[a.Name()] = keep[a.Name()] || !undone[a.Name()]
		}
		fmt.Fprintf(out, "What was left can be another terma setup's, so terma's hooks for those agents stay too; this terma sends nothing from them. If it is this setup's, install the latest terma CLI with `%s`, run `terma setup`, then `terma teardown`.\n", app.upgradeCmd())
	}
	return all.Without(func(name string) bool { return keep[name] || unchosen[name] }),
		all.Without(func(name string) bool { return keep[name] || !unchosen[name] }), errors.Join(errs...)
}

// undoAgents takes what setup wrote out of the settings of all, where this environment says
// they are.
func (app *App) undoAgents(ctx context.Context, out io.Writer, all *agents.Registry, token string) error {
	reg, deselected, err := app.undoExporters(ctx, out, all, token)
	errs := []error{err}
	// Setup leaves the status line of an agent it no longer has, and its record of it.
	for _, s := range append(reg.With[agents.StatusLiner](), deselected.With[agents.StatusLiner]()...) {
		if restored, err := s.RemoveStatusLine(); err != nil {
			errs = append(errs, fmt.Errorf("restore %s status line: %w", s.DisplayName(), err))
		} else if restored {
			fmt.Fprintf(out, "Restored the %s status line.\n", s.DisplayName())
		}
	}
	for _, n := range reg.With[agents.Notifier]() {
		if restored, err := n.RemoveNotifier(); err != nil {
			errs = append(errs, fmt.Errorf("restore %s notifier: %w", n.DisplayName(), err))
		} else if restored {
			fmt.Fprintf(out, "Restored the %s notifier.\n", n.DisplayName())
		}
	}
	for _, l := range reg.With[agents.Launched]() {
		// The function runs whichever terma PATH has, so with another there it is that one's.
		if other, err := exec.LookPath("terma"); err == nil && !app.isThis(other) {
			if shellrc.LauncherInstalled(l.LaunchCommand()) {
				fmt.Fprintf(out, "Left the %s function in your shell's startup file: it runs another terma, %s.\n", l.LaunchCommand(), output.TildePath(other))
			}
			continue
		}
		changed, edited, err := shellrc.RemoveLauncher(l.LaunchCommand())
		for _, path := range changed {
			fmt.Fprintf(out, "Removed the %s function from %s.\n", l.LaunchCommand(), output.TildePath(path))
		}
		for _, path := range edited {
			fmt.Fprintf(out, "Left the %s function in %s: it was changed after setup.\n", l.LaunchCommand(), output.TildePath(path))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("remove the %s function: %w", l.LaunchCommand(), err))
		}
	}

	say := func(what string) { fmt.Fprintln(out, strings.TrimSpace(what)) }
	if err := app.globalMode(reg).Remove(say); err != nil {
		errs = append(errs, fmt.Errorf("restore machine-wide hooks: %w", err))
	}
	return errors.Join(errs...)
}

// isThis reports whether the program at path is this terma, or what npm starts it with.
func (app *App) isThis(path string) bool {
	exe, err := app.hookExecutable()
	if err != nil {
		return false
	}
	return harness.SameFile(path, exe) || npmPackage(exe) != "" && npmPackage(path) == npmPackage(exe)
}

// npmPackage is the folder of the npm package the program at path is in, if any.
func npmPackage(path string) string {
	path, _ = filepath.EvalSymlinks(path)
	const pkg = "/node_modules/@miradorlabs/terma/"
	before, _, found := strings.Cut(filepath.ToSlash(path), pkg)
	if !found {
		return ""
	}
	return before + pkg
}

// undoMoved is undoAgents for a in each other folder where setup's records say it was
// configured, by the variable a itself finds that folder with: this environment lacks it.
func (app *App) undoMoved(ctx context.Context, out io.Writer, a agents.Movable, token string) error {
	current, err := a.Harness().ConfigPath()
	if err != nil {
		return err
	}
	ours, others := a.RelayFiles(token)
	// The pass over this environment's own settings names what is not this setup's there.
	others = slices.DeleteFunc(others, func(path string) bool { return harness.SameFile(path, current) })
	// One an earlier cleanup restored, and then failed on, holds no token any more.
	var errs []error
	for _, path := range slices.Concat(ours, others, harness.RetiredPaths(app.dir, a.Harness().Name())) {
		if path == current {
			continue
		}
		name, value := a.HomeVariable(path)
		before, set := os.LookupEnv(name)
		if err := os.Setenv(name, value); err != nil {
			return err
		}
		errs = append(errs, app.undoAgents(ctx, out, app.agents.Without(func(n string) bool { return n != a.Name() }), token))
		if set {
			_ = os.Setenv(name, before)
		} else {
			_ = os.Unsetenv(name)
		}
	}
	return errors.Join(errs...)
}
