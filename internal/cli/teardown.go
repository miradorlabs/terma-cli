package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/globalmode"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	termaproject "github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func (app *App) newTeardownCommand() *cobra.Command {
	var signOut, assumeYes bool
	cmd := &cobra.Command{
		Use:   "teardown",
		Short: "Undo terma setup on this machine: restore your agents and stop the relay",
		Long: `The machine-wide undo of ` + "`terma setup`" + `, safe to run again. The first command
after an upgrade to 0.3.4 does it by itself:

  1. Restores the settings terma changed in your coding agents (their telemetry
     exporters, status line and notifier) and removes their machine-wide hooks.
     The commit hooks terma added to repositories stay: with terma gone they only
     run the hook each one displaced. Settings that do not hold this setup's relay
     token may be another setup's: they stay, each named with how to undo it.
  2. Stops the local relay, removes its background service, and deletes its state
     (its address and any telemetry not yet delivered). Its token is set aside, so
     the hooks of agents still running start nothing and send nothing.
  3. Deletes what the hooks kept on this machine: session records, cursors and any
     events not yet delivered, and the teams' collection policies.

--sign-out also deletes the local sign-in credentials on this machine.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Refused before anything changes, so teardown never stops halfway.
			if signOut {
				cfg, err := app.loadConfig()
				if err != nil {
					return err
				}
				if cfg.APIKey != "" {
					return errNoSessionWithAPIKey
				}
			}
			if !assumeYes {
				question := "Restore your agents' settings and stop terma's relay on this machine?"
				if signOut {
					question = "Restore your agents' settings, stop terma's relay and sign out on this machine?"
				}
				ok, err := confirm(cmd, question)
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(cmd.OutOrStdout(), "Cancelled. Nothing was changed.")
					return nil
				}
			}
			out := cmd.OutOrStdout()
			then := app.saveRefreshed
			if signOut {
				then = func() error { return errors.Join(app.signOut(cmd), app.saveRefreshed()) }
			}
			err := app.undoSetup(cmd.Context(), out, !signOut, then)
			if errors.Is(err, errNotSetUp) {
				fmt.Fprintf(out, "%v, so no agent's settings were changed.\n", err)
				if signOut {
					return app.signOut(cmd)
				}
				return nil
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&signOut, "sign-out", false, "also delete this machine's local sign-in credentials")
	cmd.Flags().BoolVarP(&assumeYes, "yes", "y", false, "skip the confirmation prompt")
	return cmd
}

func (app *App) globalMode(reg *agents.Registry) globalmode.Machine {
	return globalmode.Machine{ConfigDir: app.dir, Agents: reg, Terma: app.hookExecutable, ManagedRoot: app.managedRoot}
}

// undoExporters takes the relay out of the agents' exporter settings, all that can be, and
// returns those of all whose other settings of terma's go too. Those name no setup, and another
// one may share this home: they stay with an exporter that was left or could not be undone,
// where setup's own record has other agents only, and, once any exporter was left, with every
// agent whose own was not undone.
func (app *App) undoExporters(ctx context.Context, out io.Writer, all *agents.Registry, token string) (*agents.Registry, error) {
	var chosen []string
	if file, err := config.LoadFile(app.dir); err == nil {
		for _, p := range file.Profiles {
			chosen = append(chosen, p.Harnesses...)
		}
	}
	keep := map[string]bool{}
	for _, a := range all.All() {
		keep[a.Name()] = len(chosen) > 0 && !slices.ContainsFunc(agents.Selections(a), func(s string) bool { return slices.Contains(chosen, s) })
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
			undone[e.Name()], keep[e.Name()] = true, false
		}
		for _, note := range result.Notes {
			fmt.Fprintln(out, note)
		}
		if result.Left {
			anyLeft, keep[e.Name()] = true, true
		}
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
	return all.Without(func(name string) bool { return keep[name] }), errors.Join(errs...)
}

func (app *App) hookStateDirs() []string {
	dirs := slices.Clone(hookrun.StateDirs)
	for _, k := range app.agents.With[agents.StateKeeper]() {
		dirs = append(dirs, k.StateDirs()...)
	}
	return dirs
}

// errNotSetUp is undoSetup's where 0.3.x left no trace: what the agents hold can be another
// setup's.
var errNotSetUp = errors.New("terma 0.3.x is not set up")

// undoSetup restores everything setup changed outside terma's own state and stops the relay
// for good, for teardown and for the first run of this release; it leaves the sign-in, keys and
// repositories alone. keepToken keeps the relay's token aside for a setup under the same
// sign-in (daemon.RetireToken). then, when set, runs last, once all else has succeeded and
// before a newer setup that waits for the relay's lock can start.
func (app *App) undoSetup(ctx context.Context, out io.Writer, keepToken bool, then func() error) error {
	if err := app.checkLegacyConfig(); err != nil {
		return app.stopLeftoverRelay(err)
	}
	if !app.hasSetup() {
		return fmt.Errorf("%w in %s", errNotSetUp, output.TildePath(app.stateDir))
	}
	// A reader that leaves early, as head and grep -q do, must not end this halfway.
	signal.Ignore(syscall.SIGPIPE)
	return app.withStoppedRelay(app.checkLegacyConfig, func() error {
		if claim.Enabled(app.stateDir) {
			return nil // the token could not be set aside, which withStoppedRelay reports: keep it, and retry
		}
		// An earlier run may have recorded this version: until this one is done, retry it.
		if err := errors.Join(selfupdate.ForgetRefreshed(app.stateDir), app.undoStopped(ctx, out, keepToken)); err != nil {
			return err
		}
		if then != nil {
			if err := then(); err != nil {
				return err
			}
		}
		fmt.Fprintln(out, "terma is torn down on this machine.")
		return nil
	})
}

// undoAgents takes what setup wrote out of the settings of all, where this environment says
// they are.
func (app *App) undoAgents(ctx context.Context, out io.Writer, all *agents.Registry, token string) error {
	reg, err := app.undoExporters(ctx, out, all, token)
	errs := []error{err}
	for _, s := range reg.With[agents.StatusLiner]() {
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
		changed, err := shellrc.RemoveLauncher(l.LaunchCommand())
		for _, path := range changed {
			fmt.Fprintf(out, "Removed the %s function from %s.\n", l.LaunchCommand(), output.TildePath(path))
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

// undoMoved is undoAgents for a in each other folder where setup's records say it was
// configured, by the variable a itself finds that folder with: this environment lacks it.
func (app *App) undoMoved(ctx context.Context, out io.Writer, a agents.Movable, token string) error {
	current, err := a.Harness().ConfigPath()
	if err != nil {
		return err
	}
	ours, others := a.RelayFiles(token)
	var errs []error
	for _, path := range append(ours, others...) {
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

// undoStopped is undoSetup once no relay runs. What fails keeps nothing else from being undone,
// and the token stays for the next run to finish with.
func (app *App) undoStopped(ctx context.Context, out io.Writer, keepToken bool) error {
	token, err := daemon.RetiredToken(app.stateDir)
	if err != nil {
		return err
	}
	// Before the journals, which recognise what terma wrote, go.
	errs := []error{app.undoAgents(ctx, out, app.agents, token)}
	for _, a := range app.agents.With[agents.Movable]() {
		errs = append(errs, app.undoMoved(ctx, out, a, token))
	}
	removeEmptyDir(filepath.Join(app.dir, config.SetupDir)) // only once every record has gone
	if removed, err := app.clearRelayState(); err != nil {
		errs = append(errs, fmt.Errorf("remove the relay's state: %w", err))
	} else if removed {
		fmt.Fprintln(out, "Stopped the relay and removed its state.")
	}
	errs = append(errs, app.removeHookState())
	if !keepToken && errors.Join(errs...) == nil {
		if err := daemon.DiscardRetiredToken(app.stateDir); err != nil {
			errs = append(errs, fmt.Errorf("remove the relay's token: %w", err))
		}
	}
	// Last: this can run inside the service, which its manager then stops whole.
	if removed, err := app.removeRelayService(ctx, app.stateDir); err != nil {
		errs = append(errs, fmt.Errorf("remove the relay service: %w", err))
	} else if removed {
		fmt.Fprintln(out, "Removed the relay service.")
	}
	return errors.Join(errs...)
}

var (
	// evidenceFile is a file hooks keep per session, named for a hash of what it is about.
	evidenceFile = regexp.MustCompile(`^[0-9a-f]{16,64}(\..+)?\.json(\.lock)?$`).MatchString
	// pushFile is a push that waited to be reported (rand.Text).
	pushFile = regexp.MustCompile(`^[A-Z2-7]{26}\.json$`).MatchString
	// workspaceDir is a workspace's private session store, named for a hash of its root.
	workspaceDir = regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString
)

// inWorkspace is own for the path in a workspace's session store.
func inWorkspace(own func(string) bool) func(string) bool {
	return func(path string) bool {
		workspace, rest, _ := strings.Cut(path, "/")
		return workspaceDir(workspace) && own(rest)
	}
}

// removeHookState removes what hooks kept per session, which only they would prune, and
// the policies they ran under.
func (app *App) removeHookState() error {
	errs := []error{app.clearSpool()}
	remove := func(name string, files, dirs func(string) bool) {
		_, err := app.removeOwn(name, files, dirs)
		errs = append(errs, err)
	}
	for _, name := range app.hookStateDirs() {
		remove(name, evidenceFile, noDirs)
		if agent := filepath.Dir(name); agent != "." {
			app.removeEmpty(agent)
		}
	}
	app.removeEmpty(hookrun.AgentsDir)
	remove(hookrun.PushesDir, pushFile, noDirs)
	remove(termaproject.WorkspacesDir, inWorkspace(session.OwnFile), func(path string) bool { return workspaceDir(path) || inWorkspace(session.OwnFolder)(path) })
	errs = append(errs, app.removePolicies())
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("remove the hooks' state: %w", err)
	}
	return nil
}

// removePolicies removes each file that is a team's policy, with its lock and the stamp of its
// last refresh.
func (app *App) removePolicies() error {
	_, entries, err := app.readState(config.PoliciesDir)
	if err != nil {
		return err
	}
	var own, stamps []string
	for _, e := range entries {
		team, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		if _, is, err := config.ReadPolicy(app.stateDir, team); is && err == nil {
			own = append(own, e.Name(), e.Name()+".lock")
			stamps = append(stamps, team, team+".lock")
		}
	}
	_, stampErr := app.removeOwn(filepath.Join(config.PoliciesDir, hookrun.RefreshedDir), named(stamps...), noDirs)
	_, err = app.removeOwn(config.PoliciesDir, named(own...), noDirs)
	return errors.Join(stampErr, err)
}

var errNoSessionWithAPIKey = errors.New("TERMA_API_KEY is set — there is no session to sign out of; unset it to use the stored credential")

// signOut deletes the local credentials on this machine without contacting the backend.
func (app *App) signOut(cmd *cobra.Command) error {
	// A newer setup may have signed in since teardown began.
	if err := app.checkLegacyConfig(); err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	cfg, err := app.loadConfig()
	if err != nil {
		return err
	}
	if cfg.APIKey != "" {
		return errNoSessionWithAPIKey
	}
	if cfg.ServerKeySignIn {
		if err := config.UpdateProfileIf(app.dir, cfg.ProfileName, app.checkLegacyConfig, func(p *config.Profile) { p.ServerKeySignIn, p.ServerKeyAuthURL = false, "" }); err != nil {
			return err
		}
		fmt.Fprintln(out, "Signed out of the team's server key; it keeps working until you revoke it in the Terma web app.")
	}
	creds, err := auth.Credentials(app.dir, cfg.ProfileName)
	switch {
	case secret.IsUnavailable(err):
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not read local sessions (%v).\n", err)
	case err != nil:
		return err
	case len(creds) == 0:
		if !cfg.ServerKeySignIn {
			fmt.Fprintln(out, "Already signed out.")
		}
		return nil
	}
	if err := auth.DeleteCredential(app.dir, cfg.ProfileName); secret.IsUnavailable(err) {
		return fmt.Errorf("signed out, but %w: delete the keychain items of the service %s by hand", err, secret.Service(app.dir))
	} else if err != nil {
		return err
	}
	if len(creds) > 1 {
		fmt.Fprintf(out, "Signed out of %d organizations.\n", len(creds))
	} else {
		fmt.Fprintln(out, "Signed out.")
	}
	return nil
}
