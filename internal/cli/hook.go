package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/hooks/dispatch"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/repohooks"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func HooksDisabled() bool {
	return os.Getenv("TERMA_HOOKS") == "0"
}

func parseFastHookArgs(args []string) (event string, rest []string, ok bool) {
	if len(args) < 2 || args[0] != "hook" {
		return "", nil, false
	}
	i := 1
	for i < len(args) {
		if args[i] == "--user" || args[i] == "--user=true" || args[i] == "--user=false" {
			i++
			continue
		}
		if args[i] == "--" {
			i++
			break
		}
		if strings.HasPrefix(args[i], "-") {
			return "", nil, false
		}
		break
	}
	if i >= len(args) {
		return "", nil, false
	}
	return args[i], args[i+1:], true
}

func (app *App) runHook(ctx context.Context, event string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cwd, _ := os.Getwd()
	return dispatch.Run(ctx, app.hookDeps(), dispatch.Request{
		Event: event, Args: args,
		Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Version: app.version, Debug: os.Getenv("TERMA_DEBUG") != "", HooksOff: HooksDisabled() || !app.stateReady(), Cwd: cwd,
		Getenv: os.Getenv,
	})
}

func (app *App) executeFastHook(dir, stateDir, event string, rest []string) int {
	if dispatch.IsGitHookEvent(event) {
		app.dir, app.stateDir = dir, stateDir
	} else {
		app.configure(dir, stateDir)
	}
	ctx, _, stop := signalContext()
	defer stop()
	return app.runHook(ctx, event, rest, os.Stdin, os.Stdout, os.Stderr)
}

func (app *App) newHookCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "hook <event> [args...]",
		Short:  "Internal: the runtime behind every installed hook shim",
		Hidden: true,
		Args:   cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			status := app.runHook(cmd.Context(), args[0], args[1:], cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
			if status != 0 {
				return exitWith(status)
			}
			return nil
		},
	}
	cmd.Flags().Bool("user", false, "internal: a machine-wide hook entry")
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func (app *App) hookDeps() dispatch.Deps {
	return dispatch.Deps{
		ConfigDir: app.dir,
		StateDir:  app.stateDir,
		Agents:    app.agents,
		Profile:   app.hookProfile,
		Spool:     app.openSpool,
		ClaimedRouted: func(cwd string, rt *hookrun.Routing) {
			app.claimed(cwd, func(gitDir string) bool { return rt.GitHooks(gitDir, time.Now()) })
		},
		Flush:     spawnFlush,
		AwaitPush: func(path string) { spawnDetached("spool", "await-push", path) },
		Detach:    spawnDetachedIn,
		HistoryDone: func(account, profile, enrollment, source, sessionID string) (map[string]int64, bool) {
			return history.DoneBoundary(app.stateDir, account, profile, enrollment, source, sessionID)
		},
	}
}

func (app *App) claimed(cwd string, wanted func(gitDir string) bool) {
	daemon.Spawn(app.stateDir, app.version)
	terma, err := app.hookExecutable()
	if err == nil {
		_, err = repohooks.SyncIf(app.stateDir, terma, wanted, cwd)
	}
	if err != nil && os.Getenv("TERMA_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "terma hook: this repository's commit hooks: %v\n", err)
	}
}

func (app *App) routedSnapshot(loadCfg func() (*config.Config, error)) (*config.Config, string, *hookrun.Routing) {
	var cfg *config.Config
	var stateID string
	rt := hookrun.NewRouting("", nil)
	lane, _ := readLaneAsOne(app.dir, func() (lane string, settled bool) {
		c, err := loadCfg()
		if err != nil {
			cfg, rt = nil, hookrun.NewRouting("", nil)
			return sendas.AccountUnreadable, true
		}
		was := cfg
		cfg, rt = c, hookrun.NewRouting(c.ProfileName, nil)
		if was != nil && c.ServerKeySignIn && (was.Project != c.Project || was.OrganizationID != c.OrganizationID || was.ServerKeyAuthURL != c.ServerKeyAuthURL) {
			return sendas.AccountUnreadable, true
		}
		rpath, rperr := routing.StatePath(app.stateDir, c.ProfileName)
		before := statOrNil(rpath)
		st, found, rerr := routing.Load(app.stateDir, c.ProfileName)
		if stateID != "" && st.StateID != stateID {
			return sendas.AccountUnreadable, true
		}
		stateID = st.StateID
		lane, active := app.profileIdentity(c)
		settled = unchanged(before, statOrNil(rpath))
		if found && rerr == nil && lane != "" && lane != sendas.AccountUnreadable && st.Account == lane {
			rt = hookrun.NewRouting(c.ProfileName, &st)
			rt.WithholdNotifications = !active
			return lane, settled
		}
		if rperr == nil && lane == "" {
			return "", settled
		}
		return sendas.AccountUnreadable, settled
	})
	if lane == sendas.AccountUnreadable {
		rt = hookrun.NewRouting(rt.Profile, nil)
	}
	return cfg, lane, rt
}

func (app *App) hookProfile() dispatch.Profile {
	cfg, lane, rt := app.routedSnapshot(func() (*config.Config, error) {
		return config.Load(app.dir, app.stateDir, config.Overrides{})
	})
	p := dispatch.Profile{Routing: rt}
	if cfg != nil {
		p.Agents = cfg.Harnesses
	}
	if p.ServerKey = lane == sendas.NoPersonLane; !p.ServerKey {
		p.Account = lane
	}
	if p.Routing.Usable() && daemon.Running(claim.Dir(app.stateDir)) {
		if info, ok := daemon.RunningRelay(claim.Dir(app.stateDir)); !ok || !info.Routing {
			if ok {
				daemon.Supersede(app.stateDir, app.version)
			}
			p.Routing.WithholdPlacements = true
		}
	}
	return p
}

func (app *App) profileLane(cfg *config.Config) string {
	lane, _ := app.profileIdentity(cfg)
	return lane
}

func (app *App) profileIdentity(cfg *config.Config) (string, bool) {
	if cfg.ServerKeySignIn {
		return sendas.NoPersonLane, false
	}
	if app.betweenProfileReads != nil {
		app.betweenProfileReads()
	}
	lane, _, active := auth.AccountStatus(cfg.Dir, cfg.ProfileName)
	return pairedLane(lane, cfg.Account), active
}

func (app *App) hookPolicy() config.Policy {
	cfg, err := config.Load(app.dir, app.stateDir, config.Overrides{})
	if err != nil {
		return config.NoPolicy("", "")
	}
	if !cfg.Policy.Validated() || cfg.Policy.Expired(time.Now()) {
		return config.NoPolicy(cfg.OrganizationID, cfg.AuthURL)
	}
	return cfg.Policy
}

func (app *App) openSpool() *spool.Spool {
	s, err := spool.Open(filepath.Join(app.stateDir, spool.Dir))
	if err != nil {
		return nil
	}
	return s
}

func spawnFlush() { spawnDetached("spool", "flush", "--quiet") }

func spawnDetached(args ...string) { spawnDetachedIn("", args...) }

func spawnDetachedIn(dir string, args ...string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	proc := exec.Command(exe, args...)
	proc.Dir = dir
	proc.Stdin, proc.Stdout, proc.Stderr = nil, nil, nil
	procinfo.Detach(proc)
	if err := proc.Start(); err != nil {
		return
	}
	_ = proc.Process.Release()
}
