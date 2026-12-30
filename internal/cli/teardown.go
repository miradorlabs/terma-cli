package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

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
	"github.com/miradorlabs/terma-cli/internal/shellrc"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func (app *App) newTeardownCommand() *cobra.Command {
	var signOut, assumeYes bool
	cmd := &cobra.Command{
		Use:   "teardown",
		Short: "Undo terma setup on this machine: restore your agents and stop the relay",
		Long: `The machine-wide undo of ` + "`terma setup`" + `, safe to run again:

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
			var then func() error
			if signOut {
				then = func() error { return app.signOut(cmd) }
			}
			if err := app.undoSetup(cmd.Context(), out, !signOut, then); err != nil {
				return err
			}
			fmt.Fprintln(out, "terma is torn down on this machine.")
			return nil
		},
	}
	cmd.Flags().BoolVar(&signOut, "sign-out", false, "also delete this machine's local sign-in credentials")
	cmd.Flags().BoolVarP(&assumeYes, "yes", "y", false, "skip the confirmation prompt")
	return cmd
}

func (app *App) globalMode(reg *agents.Registry) globalmode.Machine {
	return globalmode.Machine{ConfigDir: app.dir, Agents: reg, Terma: app.hookExecutable, ManagedRoot: app.managedRoot}
}

// undoExporters takes the relay out of the agents' exporter settings. leave reports an agent
// whose other settings of terma's stay too. They name no setup, so its exporter speaks for
// them: they stay with one that was left, and an agent whose exporter says nothing keeps its
// own where any was left, since another setup may share this home.
func (app *App) undoExporters(ctx context.Context, out io.Writer) (leave func(name string) bool, err error) {
	token, err := daemon.RetiredToken(app.stateDir)
	if err != nil {
		return nil, err
	}
	left, undone := map[string]bool{}, map[string]bool{}
	for _, e := range app.agents.With[agents.RelayExporter]() {
		result, err := e.UnconfigureRelay(ctx, token)
		if err != nil {
			return nil, fmt.Errorf("%s: stop sending to the relay: %w", e.DisplayName(), redactedError{err})
		}
		if len(result.Paths) > 0 {
			paths := make([]string, 0, len(result.Paths))
			for _, path := range result.Paths {
				paths = append(paths, output.TildePath(path))
			}
			fmt.Fprintf(out, "%s no longer sends to the local relay (%s).\n", e.DisplayName(), strings.Join(paths, ", "))
		}
		for _, note := range result.Notes {
			fmt.Fprintln(out, redact(note))
		}
		left[e.Name()], undone[e.Name()] = result.Left, len(result.Paths) > 0
	}
	anyLeft := slices.Contains(slices.Collect(maps.Values(left)), true)
	return func(name string) bool { return left[name] || anyLeft && !undone[name] }, nil
}

// relayTokens matches relay tokens, this setup's or another's.
var relayTokens = regexp.MustCompile(`\b[0-9a-f]{48}\b`)

// redact masks any relay token in s: what an agent's own command or file says can hold one.
func redact(s string) string { return relayTokens.ReplaceAllString(s, "***") }

type redactedError struct{ err error }

func (e redactedError) Error() string { return redact(e.err.Error()) }
func (e redactedError) Unwrap() error { return e.err }

func (app *App) hookStateDirs() []string {
	dirs := slices.Clone(hookrun.StateDirs)
	for _, k := range app.agents.With[agents.StateKeeper]() {
		dirs = append(dirs, k.StateDirs()...)
	}
	return dirs
}

// undoSetup restores everything setup changed outside terma's own state and stops the
// relay for good; it leaves the sign-in, keys and repositories alone. keepToken keeps the
// relay's token aside for a setup under the same sign-in (daemon.RetireToken). then, when
// set, runs last, before a newer setup that waits for the relay's lock can start.
func (app *App) undoSetup(ctx context.Context, out io.Writer, keepToken bool, then func() error) error {
	if err := app.checkLegacyConfig(); err != nil {
		return app.stopLeftoverRelay(err)
	}
	return app.withStoppedRelay(app.checkLegacyConfig, func(wasSetUp bool) error {
		if wasSetUp && claim.Enabled(app.stateDir) {
			return nil // the token could not be set aside, which withStoppedRelay reports: keep it, and retry
		}
		if err := app.undoStopped(ctx, out, wasSetUp, keepToken); err != nil || then == nil {
			return err
		}
		return then()
	})
}

// undoStopped is undoSetup once no relay runs. Where nothing was set up, no lock is held, and
// what is in the state directory is not this terma's to remove.
func (app *App) undoStopped(ctx context.Context, out io.Writer, wasSetUp, keepToken bool) error {
	// Before the journals and the relay's token, which recognise what terma wrote, go.
	leave, err := app.undoExporters(ctx, out)
	if err != nil {
		return err
	}
	reg := app.agents.Without(leave)
	for _, s := range reg.With[agents.StatusLiner]() {
		if restored, err := s.RemoveStatusLine(); err != nil {
			return fmt.Errorf("restore %s status line: %w", s.DisplayName(), err)
		} else if restored {
			fmt.Fprintf(out, "Restored the %s status line.\n", s.DisplayName())
		}
	}
	for _, n := range reg.With[agents.Notifier]() {
		if restored, err := n.RemoveNotifier(); err != nil {
			return fmt.Errorf("restore %s notifier: %w", n.DisplayName(), err)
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
			return fmt.Errorf("remove the %s function: %w", l.LaunchCommand(), err)
		}
	}

	// The machine-wide hooks point into the config directory, the relay service into the state directory, and both at this binary.
	say := func(what string) { fmt.Fprintln(out, strings.TrimSpace(what)) }
	if err := app.globalMode(reg).Remove(say); err != nil {
		return fmt.Errorf("restore machine-wide hooks: %w", err)
	}
	if len(reg.All()) < len(app.agents.All()) {
		fmt.Fprintf(out, "What was left can be another terma setup's, so terma's hooks for those agents stay too; this terma sends nothing from them. If it is this setup's, %s, then `terma teardown`.\n", app.sunsetFix())
	}
	removeEmptyDir(filepath.Join(app.dir, config.SetupDir)) // only once every record has gone
	if wasSetUp && !keepToken {
		if err := daemon.DiscardRetiredToken(app.stateDir); err != nil {
			return fmt.Errorf("remove the relay's token: %w", err)
		}
	}
	// A service can outlive the state directory it names.
	if removed, err := app.removeRelayService(ctx, app.stateDir); err != nil {
		return fmt.Errorf("remove the relay service: %w", err)
	} else if removed {
		fmt.Fprintln(out, "Removed the relay service.")
	}
	if !wasSetUp {
		return nil
	}
	if removed, err := app.clearRelayState(); err != nil {
		return fmt.Errorf("remove the relay's state: %w", err)
	} else if removed {
		fmt.Fprintln(out, "Stopped the relay and removed its state.")
	}
	// Only a warning: everything that had to happen in order has, and --sign-out still should.
	if err := app.removeHookState(); err != nil {
		fmt.Fprintf(out, "Warning: %v; run `terma teardown` again to finish.\n", err)
	}
	return nil
}

var (
	// evidenceFile is a file hooks keep per session, named for a hash of what it is about.
	evidenceFile = regexp.MustCompile(`^[0-9a-f]{16,64}(\..+)?\.json(\.lock)?$`).MatchString
	// pushFile is a push that waited to be reported (rand.Text).
	pushFile = regexp.MustCompile(`^[A-Z2-7]{26}\.json$`).MatchString
	// workspaceDir is a workspace's private session store, named for a hash of its root.
	workspaceDir = regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString
	noFiles      = noDirs
)

// removeHookState removes what hooks kept per session, which only they would prune, and
// the policies they ran under.
func (app *App) removeHookState() error {
	errs := []error{app.clearSpool()}
	remove := func(name string, files, dirs func(string) bool) {
		dir := filepath.Join(app.stateDir, name)
		_, err := removeOwn(dir, files, dirs)
		errs = append(errs, err)
		removeEmptyDir(dir)
	}
	for _, name := range app.hookStateDirs() {
		remove(name, evidenceFile, noDirs)
		if agent := filepath.Dir(name); agent != "." {
			removeEmptyDir(filepath.Join(app.stateDir, agent))
		}
	}
	removeEmptyDir(filepath.Join(app.stateDir, hookrun.AgentsDir))
	remove(hookrun.PushesDir, pushFile, noDirs)
	remove(termaproject.WorkspacesDir, noFiles, workspaceDir)
	errs = append(errs, app.removePolicies())
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("remove the hooks' state: %w", err)
	}
	return nil
}

// removePolicies removes each file that is a team's policy, with its lock and the stamp of its
// last refresh.
func (app *App) removePolicies() error {
	dir := filepath.Join(app.stateDir, config.PoliciesDir)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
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
	refreshed := filepath.Join(dir, hookrun.RefreshedDir)
	_, stampErr := removeOwn(refreshed, named(stamps...), noDirs)
	removeEmptyDir(refreshed)
	_, err = removeOwn(dir, named(own...), noDirs)
	removeEmptyDir(dir)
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
