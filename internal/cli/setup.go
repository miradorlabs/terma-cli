package cli

import (
	"context"
	"errors"
	"fmt"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/globalmode"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/setup"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

type setupFlags struct {
	harnesses       string
	org             string
	noBrowser       bool
	deviceAuth      bool
	assumeYes       bool
	relayService    string
	relayAddr       string
	managedConfig   string
	managedTerma    string
	verbose         bool
	insecureStorage bool
	desktopGrant    bool
	printConfig     bool
	terma           string
	shell           string
}

func (app *App) newSetupCommand() *cobra.Command {
	var f setupFlags
	cmd := &cobra.Command{
		Use:     "setup",
		Aliases: []string{"login"},
		Short:   "Sign in, load your personal workspace, choose coding agents, and write hooks",
		Long: `Gets this machine ready to use terma, once per developer:

  1. Signs you in (a browser handoff; --no-browser prints the URL instead). On a
     remote machine, --device-auth prints a URL to open in a browser on any
     device and reads the 6-character code that page shows, typed into this
     terminal within 15 minutes.
  2. Finds your personal organization and its default project; without them it
     stops and nothing is set up. If you also belong to other organizations or
     have other projects, it warns that session data goes to your personal
     project only (use the latest Terma CLI 0.3 release to keep recording for
     other organizations).
  3. Fetches your project's collection policy.
  4. Records which coding agents you work with.
  5. Points those agents' telemetry at terma's local relay, and runs the relay in
     the background (--relay-service off: started on demand instead).
  6. Writes the agents' machine-wide hooks, so a session in a repository the policy
     lists is collected for your project, and nothing anywhere else. git's
     configuration is not touched: where the policy asks for commit stamping, the
     first agent session in such a repository installs terma's hooks in its own
     .git/hooks, chaining to any hook already there. Nothing is written into a
     repository's working tree or committed files.

Run it again any time: it reuses a working sign-in, refreshes your project's policy,
and --relay-addr moves the relay off a port another program holds.

With TERMA_API_KEY set to a project server key (Ingest permission), setup signs in with
the key instead, with no browser: it sets up the key's own project, so --org and --project
take only that organization's and project's ids. Nothing else needs TERMA_API_KEY
afterwards, but setup itself does: run it again with the key set, or with a new key to
rotate it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return app.runSetup(cmd, f) },
	}
	cmd.Flags().StringVar(&f.harnesses, "harness", "", "comma-separated agents to record ("+strings.Join(app.availableAgentNames(), ", ")+"); default: a picker with the detected agents and those chosen earlier ticked")
	cmd.Flags().StringVar(&f.org, "org", "", "your personal organization, by name or id (setup refuses any other)")
	cmd.Flags().BoolVar(&f.noBrowser, "no-browser", false, "print the sign-in URL instead of opening a browser")
	cmd.Flags().BoolVar(&f.deviceAuth, "device-auth", false, "sign in from a browser on another device: print the sign-in URL and read the 6-character code it shows, typed here")
	cmd.Flags().BoolVarP(&f.assumeYes, "yes", "y", false, "skip the browser prompt and agent picker; record the agents detected on this machine, and keep those chosen earlier")
	cmd.Flags().StringVar(&f.relayService, "relay-service", "", "run the local relay as a background service: on or off (default: on, or your last choice)")
	cmd.Flags().StringVar(&f.relayAddr, "relay-addr", "", "move the local relay to this loopback address (default "+claim.DefaultAddr+", or the one recorded)")
	cmd.Flags().BoolVarP(&f.verbose, "verbose", "v", false, "show each step and what it wrote")
	cmd.Flags().BoolVar(&f.insecureStorage, "insecure-storage", false, "save credentials in plain text instead of the system keychain")
	cmd.Flags().StringVar(&f.managedConfig, "managed-config", "", "write the machine-wide hooks as managed configuration into this directory, for your organization to deploy, and exit")
	cmd.Flags().StringVar(&f.managedTerma, "managed-terma", "$HOME/.local/bin/terma", "with --managed-config: where terma is installed on the machines")
	cmd.Flags().BoolVar(&f.desktopGrant, "desktop-grant", false, "sign in with a code Terma Desktop writes on stdin (with -y, --org and --project ids)")
	_ = cmd.Flags().MarkHidden("desktop-grant")
	addPrintConfigFlags(cmd, &f)
	return cmd
}

func (app *App) runSetup(cmd *cobra.Command, f setupFlags) error {
	out := cmd.OutOrStdout()
	if f.desktopGrant {
		if err := app.checkDesktopGrant(f); err != nil {
			return err
		}
	}
	if err := checkPrintConfigFlags(cmd, f); err != nil {
		return err
	}
	if f.printConfig {
		return app.printConfig(out, f)
	}
	if f.managedConfig != "" {
		files, err := globalmode.WriteManaged(app.agents, f.managedConfig, f.managedTerma)
		if err != nil {
			return err
		}
		for _, p := range files {
			fmt.Fprintln(out, "Wrote "+output.TildePath(p))
		}
		fmt.Fprintln(out, "Deploy them as the README there says; each developer still runs `terma setup` once.")
		return nil
	}
	cfg, err := app.loadConfig()
	if err != nil {
		return err
	}
	if f.desktopGrant && cfg.APIKey != "" {
		return errors.New("TERMA_API_KEY is set — unset it for Terma Desktop to sign in as the developer")
	}
	headerOut := out
	if f.desktopGrant {
		headerOut = cmd.ErrOrStderr()
	}
	if p := style.For(headerOut); p.Enabled() {
		fmt.Fprintln(headerOut, style.Header(p, app.setupHeaderInfo(cfg, p)))
	}
	switch f.relayService {
	case "", "on", "off":
	default:
		return fmt.Errorf("--relay-service %q: want on or off", f.relayService)
	}
	if f.relayAddr != "" {
		if err := checkRelayAddr(f.relayAddr); err != nil {
			return err
		}
		if strings.TrimSpace(f.harnesses) != "" && app.relayMoves(f.relayAddr) {
			return errors.New("--relay-addr moves the relay every agent uses: run `terma setup --relay-addr " + f.relayAddr + "` without --harness")
		}
	}
	if _, err := app.readSetupRecords(); err != nil {
		return fmt.Errorf("nothing was set up: %w", err)
	}
	ui := newSetupUI(out, f.verbose)
	ui.title, ui.warnTitle = "Setup complete", "Almost done. Finish the steps marked !"
	recorded := false
	project := ""
	var disc *setupDiscovery
	sp := app.startSpinner(cmd.ErrOrStderr())
	defer sp.Stop()
	storage := setupStorage{insecure: f.insecureStorage}
	if !f.desktopGrant {
		storage.keychainOut = stopFirst{sp, cmd.ErrOrStderr()}
	}
	wantOrg := parseOrgRef(f.org)
	phase := func(text string) {
		if !f.verbose && !f.desktopGrant {
			sp.Start(text)
		}
	}
	scoped := strings.TrimSpace(f.harnesses) != ""
	steps := setup.Steps{
		Scoped: scoped,
		SignIn: func(ctx context.Context, cfg *config.Config) (*config.Config, error) {
			var (
				err  error
				cred *auth.Credential
				ws   workspace
			)
			if f.desktopGrant {
				cfg, cred, ws, err = app.signInWithGrant(cmd, cfg, wantOrg.ID, &storage)
				if err == nil {
					err = matchSetupWorkspace(ws, wantOrg, cfg.ProjectID)
				}
			} else {
				opts := signInOptions{noBrowser: f.noBrowser, deviceAuth: f.deviceAuth, pauseBeforeBrowser: !f.assumeYes, org: wantOrg, storage: &storage}
				cred, ws, err = app.signIn(cmd, cfg, opts)
				if err == nil {
					cfg, err = app.loadConfig()
				}
			}
			if err == nil {
				disc, err = app.discoverSetup(ctx, cfg, cred, ws)
			}
			if err == nil {
				fmt.Fprintln(out)
				ui.Summary("Signed in", signedInAs(cfg, ws.org))
				if notice := ws.routingNotice(); notice != "" {
					if !f.desktopGrant {
						sp.Stop()
						writeRoutingWarning(out, notice)
					}
					ui.Caution("Routing", notice)
				}
				reportCredentialStore(ui, cfg, f.insecureStorage)
				app.settleSecrets(ui, cfg, f.insecureStorage, storage.keychainOut)
			} else if storage.changed {
				_ = config.UpdateFile(app.dir, func(file *config.File) { file.InsecureStorage = !storage.insecure })
				_ = auth.Relocate(app.dir)
			}
			return cfg, err
		},
		ChooseAgents: func(ctx context.Context, cfg *config.Config) ([]string, error) {
			names, err := app.chooseHarnesses(cmd, f, cfg.Harnesses)
			if err == nil {
				err = app.tooOldToConnect(ctx, names)
			}
			if err != nil {
				return nil, err
			}
			phase("Applying your project's policy…")
			return names, nil
		},
		Recorded: func(names []string) {
			recorded = true
			if len(names) == 0 {
				ui.Warn("Agents", "none chosen")
				ui.Then("Run `terma setup` again to choose your coding agents.")
			} else {
				ui.Summary("Agents", strings.Join(app.adapterDisplayNames(names), ", "))
			}
		},
		SetupProjects: func(_ context.Context, cfg *config.Config) (config.Policy, error) {
			pol, name, err := app.setupProjects(cfg, disc, ui)
			project = name
			return pol, err
		},
		ConnectRelay: func(ctx context.Context, names []string) error {
			phase("Starting the relay…")
			moved := f.relayAddr != "" && app.relayMoves(f.relayAddr)
			if f.relayAddr != "" {
				if err := app.moveRelay(f.relayAddr); err != nil {
					return err
				}
			}
			err := app.connectMachineRelay(ctx, names, f.relayService, scoped, relayReport{
				ok: func(label, what string) {
					if label == "Relay" {
						ui.Summary(label, what)
					} else {
						ui.OK(label, what)
					}
				},
				warn: func(label, what string) {
					ui.Warn(label, what)
				},
				then:       ui.Then,
				detail:     ui.Detail(),
				relayMoved: moved,
			})
			if err != nil {
				ui.drop("Agents")
			}
			return err
		},
		MachineHooks: func(_ context.Context, names []string) error {
			phase("Writing agent hooks…")
			machine := app.globalMode()
			machine.Only = scoped
			ro, err := machine.Apply(names, func(what string) { ui.OK("Machine", what) },
				func(what string) { ui.Summary("Machine", what) }, ui.Then)
			for _, h := range ro {
				if h.Removing {
					ui.Warn(h.Display, readOnlyRemoveHint(h.Path, false))
				} else {
					ui.Warn(h.Display, app.readOnlyAgentHint(h.Agent, h.Path, ""))
				}
			}
			if err != nil {
				return err
			}
			for _, name := range names {
				if a, ok := app.agents.Find[agents.CoachLimited](name); ok {
					ui.Caution(a.DisplayName(), "no Terma coach: "+a.CoachUnsupported())
				}
			}
			return app.setupStatusLine(stopFirst{sp, cmd.ErrOrStderr()}, ui, names, scoped)
		},
		CheckIn: func(ctx context.Context) {
			phase("Checking in…")
			if ok, what := daemon.CheckIn(ctx, app.stateDir); ok {
				ui.Summary("Check-in", what)
			} else {
				ui.Warn("Check-in", what)
			}
		},
	}
	if cfg.APIKey != "" {
		app.useServerKey(&steps, ui, wantOrg, &project, f.insecureStorage)
	}
	res, err := setup.Run(cmd.Context(), cfg, steps)
	sp.Stop()
	if errors.Is(err, errCancelled) {
		switch {
		case project != "":
			fmt.Fprintf(out, "Cancelled; your chosen agents and initial project (%s) stay recorded. Run `terma setup` again to finish.\n", project)
		case recorded:
			fmt.Fprintln(out, "Cancelled before a project was selected; the agents above stay recorded.")
		default:
			fmt.Fprintln(out, "Cancelled. Nothing was recorded.")
		}
		return nil
	}
	if failure, ok := errors.AsType[*auth.GrantError](err); ok && f.desktopGrant {
		return writeGrantFailure(out, cmd.ErrOrStderr(), failure)
	}
	if hookExe, herr := app.hookExecutable(); herr == nil {
		reportNixStorePath(ui, hookExe)
	}
	if err != nil {
		ui.printLines()
		return err
	}
	if res.Policy.Global() {
		ui.Summary("Collects", "Every session and commit on this machine.")
	}
	app.reportUpdates(ui)
	ui.Then(doctorStep)
	ui.finish()
	return nil
}

func reportNixStorePath(ui *setupUI, hookExe string) {
	if !procinfo.IsNixStorePath(hookExe) {
		return
	}
	ui.Warn("Binary", "Running terma from a Nix store path ("+output.TildePath(hookExe)+"); nix-collect-garbage can remove it and break hooks, agent telemetry configuration, and the relay service. Install terma into your Nix profile or Home Manager configuration, then re-run terma setup.")
}

func (app *App) reportUpdates(ui *setupUI) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	p, err := selfupdate.LoadPreferences(app.dir)
	if err != nil {
		return
	}
	install := selfupdate.InstallOf(exe, app.version)
	if install.Method == semconv.TermaInstallMethodSource {
		return
	}
	ui.Summary("Updates", updatesSummary(install, p.Auto))
}

type stopFirst struct {
	sp progressSpinner
	w  io.Writer
}

func (s stopFirst) Write(b []byte) (int, error) {
	s.sp.Stop()
	return s.w.Write(b)
}
