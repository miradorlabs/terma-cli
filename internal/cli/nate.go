package cli

import (
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const (
	termaModulePath           = "github.com/miradorlabs/terma-cli"
	defaultNateSignOutTimeout = 5 * time.Second
)

func (app *App) newNateCommand() *cobra.Command {
	var assumeYes bool
	cmd := &cobra.Command{
		Use:    "nate",
		Short:  "Remove Terma from this machine",
		Hidden: true,
		Args:   cobra.NoArgs,
		Long: `Restore user settings that Terma changed, remove machine routing and local
Terma state, then delete installed Terma executables. This is intended for testing
onboarding from a clean machine.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !assumeYes {
				ok, err := confirm(cmd, "Are you sure you want to do this? It will remove everything related to Terma on this machine.")
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(cmd.OutOrStdout(), "Cancelled. Nothing was removed.")
					return nil
				}
			}
			return app.runNate(cmd)
		},
	}
	cmd.Flags().BoolVarP(&assumeYes, "yes", "y", false, "skip the confirmation prompt")
	return cmd
}

func (app *App) runNate(cmd *cobra.Command) error {
	out := cmd.OutOrStdout()

	if err := app.undoSetup(cmd.Context(), out, false); err != nil {
		return err
	}

	app.nateSignOut(cmd)

	for _, dir := range slices.Compact([]string{app.dir, app.stateDir}) {
		if err := removeTermaDir(dir); err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed local state from %s.\n", output.TildePath(dir))
	}

	paths := app.nateBinaryCandidates()
	for _, path := range paths {
		if err := app.nateRemoveBinary(cmd, path); err != nil {
			return fmt.Errorf("remove Terma executable %s: %w", path, err)
		}
		fmt.Fprintf(out, "Removed executable %s.\n", output.TildePath(path))
	}
	if len(paths) == 0 {
		fmt.Fprintln(out, "No installed Terma executable was found.")
	}
	fmt.Fprintln(out, "Terma has been removed. A new install will start with a fresh configuration.")
	return nil
}

type natePendingRevoke struct {
	cfg  *config.Config
	cred *auth.Credential
	err  error
}

func (app *App) nateSignOut(cmd *cobra.Command) {
	timeout := app.nateSignOutTimeout
	if timeout <= 0 {
		timeout = defaultNateSignOutTimeout
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
	defer cancel()

	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	profiles, err := auth.Profiles(app.dir)
	if err != nil {
		fmt.Fprintf(errOut, "Note: could not read stored credentials to sign out (%v); continuing removal.\n", err)
	}

	pending := make([]natePendingRevoke, 0, len(profiles))
	for _, profile := range profiles {
		if ctx.Err() != nil {
			fmt.Fprintf(errOut, "Note: could not read the session to revoke it server-side (%v): %s; continuing removal.\n", ctx.Err(), sessionLeftToExpire)
			break
		}
		if item, ok := app.nateCollectSession(ctx, errOut, profile); ok {
			pending = append(pending, item)
		}
	}

	var wg sync.WaitGroup
	for i := range pending {
		wg.Go(func() {
			pending[i].err = app.revokeSession(ctx, pending[i].cfg, pending[i].cred)
		})
	}
	if auth.HasLegacySignIns(app.dir) {
		if cfg, err := app.loadConfig(); err == nil {
			wg.Go(func() { app.retireLegacySessions(ctx, cfg.AuthURL) })
		} else {
			_ = auth.ForgetLegacy(app.dir)
		}
	}
	wg.Wait()
	_ = coach.WipeServer(app.stateDir, "")

	revoked := false
	for _, item := range pending {
		if item.err != nil {
			fmt.Fprintf(errOut, "Note: could not revoke the session server-side (%v): %s; continuing removal.\n", item.err, sessionLeftToExpire)
			continue
		}
		revoked = true
	}
	if revoked {
		fmt.Fprintln(out, "Signed out.")
	}
}

func (app *App) nateCollectSession(ctx context.Context, errOut io.Writer, profile string) (natePendingRevoke, bool) {
	overrides := app.configOverrides()
	overrides.Profile = profile
	cfg, err := config.Load(app.dir, app.stateDir, overrides)
	if err != nil {
		fmt.Fprintf(errOut, "Note: could not load config to revoke the session (%v); continuing removal.\n", err)
		if ctx.Err() == nil {
			_ = auth.DeleteCredentialContext(ctx, app.dir, profile)
		}
		return natePendingRevoke{}, false
	}

	var cred *auth.Credential
	err = auth.Locked(ctx, app.dir, func(tx *auth.Tx) error {
		var err error
		if cred, err = tx.Load(profile); err != nil {
			cred = nil
			return err
		}
		err = tx.SignOutIf(profile, cred.RefreshToken)
		if still, lerr := auth.LoadIdentity(app.dir, profile); (lerr == nil && still.SessionID == cred.SessionID) ||
			(lerr != nil && !errors.Is(lerr, auth.ErrNotLoggedIn)) {
			cred = nil
		}
		return err
	})
	if secret.IsUnavailable(err) && cred != nil {
		fmt.Fprintf(errOut, "Note: could not remove the sign-in from the system keychain (%v; service %s); continuing removal.\n", err, secret.Service(app.dir))
	}
	if cred != nil {
		return natePendingRevoke{cfg: cfg, cred: cred}, true
	}
	if err != nil && !errors.Is(err, auth.ErrNotLoggedIn) {
		fmt.Fprintf(errOut, "Note: could not read the session to revoke it server-side (%v): %s; continuing removal.\n", err, sessionLeftToExpire)
		if ctx.Err() == nil && (secret.IsUnavailable(err) || errors.Is(err, auth.ErrTokensUnreadable)) {
			_ = auth.DeleteCredentialContext(ctx, app.dir, profile)
		}
	}
	return natePendingRevoke{}, false
}

func removeTermaDir(path string) error {
	path = filepath.Clean(path)
	if path == "." || path == string(filepath.Separator) {
		return fmt.Errorf("refusing to remove unsafe Terma directory %q", path)
	}
	if home, err := os.UserHomeDir(); err == nil && samePath(path, home) {
		return fmt.Errorf("refusing to remove the home directory as a Terma directory: %s", path)
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove Terma directory %s: %w", path, err)
	}
	return nil
}

func samePath(a, b string) bool {
	a, errA := filepath.Abs(a)
	b, errB := filepath.Abs(b)
	return errA == nil && errB == nil && filepath.Clean(a) == filepath.Clean(b)
}

func (app *App) installedTermaBinaries() []string {
	name := "terma"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	current, _ := os.Executable()
	var candidates []string
	if filepath.Base(current) == name {
		candidates = append(candidates, current)
	}
	if path, err := exec.LookPath(name); err == nil {
		candidates = append(candidates, path)
	}
	for _, dir := range append(filepath.SplitList(os.Getenv("PATH")), app.binDirs()...) {
		if dir != "" {
			candidates = append(candidates, filepath.Join(dir, name))
		}
	}

	seen := map[string]bool{}
	paths := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		candidate, err := filepath.Abs(candidate)
		if err != nil || seen[candidate] || !isTermaBinary(candidate) {
			continue
		}
		seen[candidate] = true
		paths = append(paths, candidate)
		if target := doctor.InstalledBinary(candidate); target != candidate {
			if target, err = filepath.Abs(target); err == nil && !seen[target] && isTermaBinary(target) {
				seen[target] = true
				paths = append(paths, target)
			}
		}
	}
	slices.SortStableFunc(paths, func(a, b string) int {
		switch {
		case samePath(b, current) && !samePath(a, current):
			return -1
		case samePath(a, current) && !samePath(b, current):
			return 1
		}
		return 0
	})
	return paths
}

func isTermaBinary(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() || info.Mode()&(fs.ModeSymlink|0o111) == 0 {
		return false
	}
	build, err := buildinfo.ReadFile(doctor.InstalledBinary(path))
	return err == nil && build.Main.Path == termaModulePath
}

func removeNateBinary(cmd *cobra.Command, path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if !errors.Is(err, fs.ErrPermission) || !output.Interactive() || runtime.GOOS == "windows" {
		return err
	}
	sudo, lookErr := exec.LookPath("sudo")
	if lookErr != nil {
		return err
	}
	c := exec.CommandContext(cmd.Context(), sudo, "rm", "--", path)
	c.Stdin = cmd.InOrStdin()
	c.Stdout = cmd.OutOrStdout()
	c.Stderr = cmd.ErrOrStderr()
	if sudoErr := c.Run(); sudoErr != nil {
		return fmt.Errorf("%w (sudo removal also failed: %w)", err, sudoErr)
	}
	return nil
}
