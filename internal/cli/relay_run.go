package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (app *App) newRelayRunCommand() *cobra.Command {
	var idle time.Duration
	var addr string
	var quiet, asService, follow bool
	var launch daemon.Launch
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the relay in the foreground until it has been idle for --idle",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !app.stateReady() {
				if !asService {
					return errTornDown
				}
				if err := app.awaitSetUp(cmd.Context(), cmd.ErrOrStderr()); err != nil {
					return err
				}
			}
			dir, err := daemon.Dir(app.stateDir)
			if err != nil {
				return err
			}
			cfg, err := app.loadConfig()
			if err != nil {
				return err
			}
			daemon.Prepare(cfg)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			deps := app.relayDeps()
			log := daemon.NewLog(dir)
			defer log.Close()
			engine := deps.Engine(ctx, app.stateDir, cfg, daemon.SettingsFromEnv(), cmd.ErrOrStderr())
			projectWorker, onRelay := daemon.BindProjects(deps, cfg, &engine)
			engine.Warnf = log.Printf
			install := app.installed()
			engine.InstallMethod = install.Method
			engine.UpdateAuto = func() string { return app.updateAuto(install) }
			res, err := daemon.Run(ctx, daemon.Config{
				StateDir: app.stateDir, Addr: addr, Idle: idle, Service: asService, Follow: follow, Launch: launch, Environment: cfg.Environment, Version: app.version, Log: log,
				Engine: engine,
				OnRelay: func(r *relay.Relay) {
					names, skipped := app.serverKeyProfilesToMigrate()
					wrote, err := app.writeServerKeyRouting(names)
					err = errors.Join(skipped, err)
					for _, path := range wrote {
						log.Printf("wrote %s: the routing state of a server-key profile set up before project routing", path)
					}
					if err != nil {
						log.Printf("a server-key profile's routing state could not be written (%v): run `terma setup` with TERMA_API_KEY set", err)
					}
					onRelay(r)
				},
				Workers: []func(context.Context){projectWorker, app.sweepHookState},
				Updater: app.relayUpdater(install),
				Listening: func(at net.Addr, hold time.Duration) {
					if !quiet {
						fmt.Fprintf(cmd.OutOrStdout(), "Relay listening on %s (hold %s, idle exit %s).\n", at, hold, idle)
					}
				},
			})
			if err != nil {
				if res.LastBeatDue() {
					res.ExitBeat()
				}
				return err
			}
			if res.AlreadyRunning && !quiet {
				fmt.Fprintln(cmd.OutOrStdout(), "The relay is already running.")
			}
			return app.afterRelay(res, install, cmd.ErrOrStderr())
		},
	}
	cmd.Flags().DurationVar(&idle, "idle", 8*time.Hour, "exit after this long with no export and nothing held or queued (0: never)")
	cmd.Flags().StringVar(&addr, "addr", "", "listen here instead of the address `terma setup` recorded")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "print nothing")
	cmd.Flags().BoolVar(&asService, "service", false, "run as the relay service")
	cmd.Flags().Var(&launch, "launch", "what started this relay: hook or manual")
	_ = cmd.Flags().MarkHidden("launch")
	cmd.Flags().BoolVar(&follow, "follow", false, "wait for the running relay to stop, then run in its place")
	_ = cmd.Flags().MarkHidden("follow")
	_ = cmd.Flags().MarkHidden("service")
	return cmd
}

const (
	notSetUpHold = 10 * time.Minute
	notSetUpPoll = time.Second
)

func (app *App) awaitSetUp(ctx context.Context, log io.Writer) error {
	fmt.Fprintf(log, "%s terma relay: error: state not migrated: run `terma setup` (terma %s captures nothing until it has)\n", time.Now().UTC().Format(time.RFC3339), app.version)
	hold := time.NewTimer(notSetUpHold)
	defer hold.Stop()
	poll := time.NewTicker(notSetUpPoll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return exitWith(ExitNotSetUp)
		case <-hold.C:
			return exitWith(ExitNotSetUp)
		case <-poll.C:
			if app.stateReady() {
				return nil
			}
		}
	}
}

func (app *App) afterRelay(res daemon.Result, install selfupdate.Install, out io.Writer) error {
	if res.Updated && !res.SetupGone {
		signal.Reset(os.Interrupt, syscall.SIGTERM)
		ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
		if err := app.backgroundStep(ctx, out, install.Terma(), "update", "--refresh"); err != nil {
			fmt.Fprintf(out, "terma: the relay could not refresh what terma installed for the new release: %v\n", err)
		}
		cancel()
		if !res.Service {
			app.spawnRelay(install.Terma(), app.stateDir, res.Installed)
		}
	}
	if res.LastBeatDue() {
		res.ExitBeat()
	}
	if res.Restart() {
		return exitWith(ExitRestart)
	}
	return nil
}

func (app *App) relayUpdater(install selfupdate.Install) *daemon.Updater {
	if !install.CanUpdate() {
		return nil
	}
	client := app.updateClient()
	client.RunsHomebrew = true
	var put relayInstalls
	return &daemon.Updater{Every: daemon.UpdateEvery, Update: func(ctx context.Context) (daemon.Pass, error) {
		unlock, err := selfupdate.Lock(app.stateDir)
		if err != nil {
			return daemon.Pass{}, nil
		}
		replaced := client.Replaced(install.Exe)
		unlock()
		if replaced {
			return put.replaced(app.replacedBy(ctx, install)), nil
		}
		if app.updateAuto(install) != semconv.TermaUpdateAutoOn {
			return daemon.Pass{}, nil
		}
		o := client.Auto(ctx, app.dir, app.stateDir, install.Exe, nil)
		if o.Replaced {
			return put.replaced(app.replacedBy(ctx, install)), nil
		}
		return put.installed(o.Installed), o.Err
	}}
}

type relayInstalls struct{ last string }

func (r *relayInstalls) installed(version string) daemon.Pass {
	if version != "" {
		r.last = version
	}
	return daemon.Pass{Installed: version}
}

func (r *relayInstalls) replaced(version string) daemon.Pass {
	if version == "" || version == r.last {
		return daemon.Pass{}
	}
	r.last = version
	return daemon.Pass{Installed: version, Replaced: true}
}

func (app *App) replacedBy(ctx context.Context, install selfupdate.Install) string {
	installed, err := selfupdate.InstalledVersion(ctx, install.Terma())
	if err != nil {
		return ""
	}
	return installed
}

func (app *App) installed() selfupdate.Install {
	exe, err := os.Executable()
	if err != nil {
		exe = ""
	}
	install := selfupdate.InstallOf(exe, app.version)
	if app.binary == nil {
		install.Exe = ""
	}
	return install
}

func (app *App) updateAuto(install selfupdate.Install) string {
	p, _ := selfupdate.LoadPreferences(app.dir)
	return install.Automatic(p, os.Getenv)
}

func (app *App) sweepHookState(ctx context.Context) {
	dirs := app.hookStateDirs()
	for {
		hookrun.Sweep(app.stateDir, time.Now(), dirs)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

func (app *App) hookStateDirs() []string {
	dirs := slices.Clone(hookrun.StateDirs)
	for _, k := range app.agents.With[agents.StateKeeper]() {
		dirs = append(dirs, k.StateDirs()...)
	}
	return dirs
}
