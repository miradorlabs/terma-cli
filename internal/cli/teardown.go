package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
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
     run the hook each one displaced.
  2. Stops the local relay, removes its background service, and deletes its state
     (its address and any telemetry not yet delivered). Its token is set aside, so
     the hooks of agents still running start nothing and send nothing.
  3. Deletes what the hooks kept on this machine: session records, cursors and any
     events not yet delivered, and the projects' collection policies, which the next
     setup fetches again.

It first says how many hook events and telemetry records are still waiting to be
sent, and at the end how many it deleted.

Your sign-in is kept, so ` + "`terma setup`" + ` sets this machine up again in seconds,
with the relay's token as it was: agents still running keep reporting without a restart.
--sign-out also revokes the sign-in, and the next setup mints a new token. On a
machine set up with a server key, it stops the key being this machine's sign-in; the
key itself is revoked in the Terma web app.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if signOut {
				cfg, err := app.loadConfig()
				if damaged, ok := errors.AsType[*config.DamagedFileError](err); ok {
					return fmt.Errorf("%s cannot be read, so nothing was changed: move it aside, then run `terma teardown --sign-out` again", damaged.Path)
				}
				if err != nil {
					return err
				}
				if cfg.APIKey != "" {
					return errNoSessionWithAPIKey
				}
			}
			out := cmd.OutOrStdout()
			app.warnUndelivered(out)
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
					fmt.Fprintln(out, "Cancelled. Nothing was changed.")
					return nil
				}
			}
			if err := app.undoSetup(cmd.Context(), out, !signOut); err != nil {
				return err
			}
			if signOut {
				if err := app.signOut(cmd); err != nil {
					return err
				}
			}
			fmt.Fprintln(out, "terma is torn down on this machine; `terma setup` sets it up again.")
			return nil
		},
	}
	cmd.Flags().BoolVar(&signOut, "sign-out", false, "also revoke this machine's sign-in")
	cmd.Flags().BoolVarP(&assumeYes, "yes", "y", false, "skip the confirmation prompt")
	return cmd
}

func (app *App) undoSetup(ctx context.Context, out io.Writer, keepToken bool) error {
	unlock, err := selfupdate.LockRefresh(ctx, app.stateDir, true)
	if err != nil {
		unlock = func() {}
	}
	release := sync.OnceFunc(unlock)
	defer release()
	if ctx.Err() != nil {
		return fmt.Errorf("teardown stopped while waiting for a refresh of agent configs: %w", ctx.Err())
	}
	restore := app.newAgentRestore(out)
	setups, unread := app.setupsNewestFirst()
	for _, at := range slices.Concat(setups, setups[:len(setups)-1]) {
		restore.app = at
		if err := at.inEveryAgentHome(out, func() error { return restore.run(ctx) }); err != nil {
			return err
		}
		at.nameUnvisitedConfigs(out, restore.visited)
	}
	for _, at := range setups {
		if len(restore.warned) == 0 {
			if err := os.Remove(at.agentHomesPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove the record of agent folders: %w", err)
			}
		}
		_ = os.Remove(filepath.Join(at.dir, config.SetupDir))
	}
	if unread != nil {
		return fmt.Errorf("the restore is incomplete, so the relay was left as it is: %w; make that readable, or move it aside, then run this again", unread)
	}
	if n := len(restore.warned); n > 0 {
		defer fmt.Fprintf(out, "%d read-only file(s) still hold terma's settings; the steps marked ! say how to remove them.\n", n)
	} else if err := os.Remove(app.setupDirsPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the record of config folders: %w", err)
	}
	if err := app.retireRelayToken(keepToken); err != nil {
		return fmt.Errorf("remove the relay's token: %w", err)
	}
	if removed, err := daemon.RemoveService(ctx, app.stateDir); err != nil {
		return fmt.Errorf("remove the relay service: %w", err)
	} else if removed {
		fmt.Fprintln(out, "Removed the relay service.")
	}
	dir := claim.Dir(app.stateDir)
	daemon.Stop(dir)
	lost := app.undelivered()
	if _, err := os.Stat(dir); err == nil {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove the relay's state: %w", err)
		}
		fmt.Fprintln(out, "Stopped the relay and removed its state.")
	}
	if app.stateDir != "" {
		if err := os.Remove(filepath.Join(app.stateDir, config.StateFormatFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("mark terma's state torn down: %w", err)
		}
	}
	release()
	if err := app.removeRoutingState(); err != nil {
		return fmt.Errorf("remove routing state: %w", err)
	}
	if err := app.removeHookState(keepToken); err != nil {
		fmt.Fprintf(out, "Warning: %v; run `terma teardown` again to finish.\n", err)
	} else if lost.any() {
		fmt.Fprintf(out, "Deleted %s that had not been sent.\n", lost)
	}
	return nil
}

func (app *App) removeRoutingState() error {
	profiles, err := app.routingProfilesToRemove()
	if err != nil {
		return err
	}
	var errs []error
	for _, profile := range profiles {
		if derr := app.removeProfileRoutingState(profile); derr != nil {
			errs = append(errs, fmt.Errorf("profile %q: %w", profile, derr))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(app.stateDir, routing.StatesDir))
	return nil
}

func (app *App) routingProfilesToRemove() ([]string, error) {
	seen := map[string]struct{}{}
	add := func(name string) {
		if _, err := routing.StatePath(app.stateDir, name); err == nil {
			seen[name] = struct{}{}
		}
	}
	add(config.DefaultProfile)
	if cfg, err := app.loadConfig(); err == nil {
		add(cfg.ProfileName)
	}
	if file, err := config.LoadFile(app.dir); err == nil && file != nil {
		add(file.ActiveProfile)
		for name := range file.Profiles {
			add(name)
		}
	}
	entries, err := os.ReadDir(filepath.Join(app.stateDir, routing.StatesDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		add(strings.TrimSuffix(name, ".json"))
	}
	profiles := make([]string, 0, len(seen))
	for profile := range seen {
		profiles = append(profiles, profile)
	}
	slices.Sort(profiles)
	return profiles, nil
}

func (app *App) removeProfileRoutingState(profile string) error {
	for range 3 {
		st, found, err := routing.Load(app.stateDir, profile)
		if err != nil {
			err = routing.DeleteCorrupt(app.stateDir, profile)
		} else if !found {
			err = routing.ErrNoState
		} else {
			err = routing.Delete(app.stateDir, profile, st.Expect())
		}
		if err == nil || errors.Is(err, routing.ErrNoState) {
			return nil
		}
		if errors.Is(err, routing.ErrStaleGeneration) {
			continue
		}
		return err
	}
	return routing.ErrStaleGeneration
}

func (app *App) removeHookState(keepToken bool) error {
	keep := []string{setupDirsFile}
	if keepToken {
		keep = keptWithoutState
	}
	if err := app.removeState(keep...); err != nil {
		return fmt.Errorf("remove terma's state: %w", err)
	}
	return nil
}

func (app *App) retireRelayToken(keep bool) error {
	account, authURL := "", ""
	if !keep {
		if err := daemon.DiscardRetiredToken(app.stateDir); err != nil {
			return err
		}
	} else if cfg, err := app.loadConfig(); err == nil {
		account, authURL = daemon.Identity(cfg)
	}
	return daemon.RetireToken(app.stateDir, account, authURL)
}

var errNoSessionWithAPIKey = errors.New("TERMA_API_KEY is set — there is no session to sign out of; unset it to use the stored credential")

const (
	sessionLeftToExpire = "it is gone from this machine, but may stay valid on the server until it expires"
	signedOutHereOnly   = "Signed out on this machine only."
)

func (app *App) signOut(cmd *cobra.Command) error {
	out := cmd.OutOrStdout()
	cfg, err := app.loadConfig()
	if err != nil {
		return err
	}
	defer func() { _ = coach.WipeServer(app.stateDir, "") }()
	if cfg.APIKey != "" {
		return errNoSessionWithAPIKey
	}
	if cfg.ServerKeySignIn {
		if err := config.UpdateProfile(app.dir, cfg.ProfileName, func(p *config.Profile) { p.SetServerKeySignIn(false, "") }); err != nil {
			return err
		}
		fmt.Fprintln(out, "Signed out of the project's server key; it keeps working until you revoke it in the Terma web app.")
	}
	var cred *auth.Credential
	err = auth.Locked(cmd.Context(), app.dir, func(tx *auth.Tx) error {
		var err error
		if cred, err = tx.Load(cfg.ProfileName); err != nil {
			cred = nil
			return err
		}
		err = tx.SignOutIf(cfg.ProfileName, cred.RefreshToken)
		if still, lerr := auth.LoadIdentity(app.dir, cfg.ProfileName); (lerr == nil && still.SessionID == cred.SessionID) ||
			(lerr != nil && !errors.Is(lerr, auth.ErrNotLoggedIn)) {
			cred = nil
		}
		return err
	})
	done := "Signed out."
	if cred != nil {
		if err := app.revokeSession(cmd.Context(), cfg, cred); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not revoke the session server-side (%v): %s.\n", err, sessionLeftToExpire)
			done = signedOutHereOnly
		}
	}
	legacy := auth.HasLegacySignIns(app.dir)
	switch {
	case err == nil:
	case cred != nil && secret.IsUnavailable(err):
		return fmt.Errorf("signed out, but %w: delete the keychain items of the service %s by hand", err, secret.Service(app.dir))
	case cred != nil:
		return err
	case errors.Is(err, auth.ErrNotLoggedIn) && !legacy:
		if !cfg.ServerKeySignIn {
			fmt.Fprintln(out, "Already signed out.")
		}
		return nil
	case errors.Is(err, auth.ErrNotLoggedIn):
	case secret.IsUnavailable(err) || errors.Is(err, auth.ErrTokensUnreadable):
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not read the session to revoke it server-side (%v): %s.\n", err, sessionLeftToExpire)
		done = signedOutHereOnly
		if err := auth.DeleteCredential(app.dir, cfg.ProfileName); secret.IsUnavailable(err) {
			return fmt.Errorf("signed out, but %w: delete the keychain items of the service %s by hand", err, secret.Service(app.dir))
		} else if err != nil {
			return err
		}
	default:
		return err
	}
	app.retireLegacySessions(cmd.Context(), cfg.AuthURL)
	fmt.Fprintln(out, done)
	return nil
}
