package cli

import (
	"context"
	"errors"
	"fmt"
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
		Short:   "Sign in, load your organizations and projects, choose coding agents, and write hooks",
		Long: `Gets this machine ready to use terma, once per developer:

  1. Signs you in (a browser handoff; --no-browser prints the URL instead).
  2. Fetches your organizations, projects, and collection policies, and asks which of
     your organizations' projects to send to (--org or --project narrows setup to one).
     With only a personal organization, there is nothing to ask.
  3. Records which coding agents you work with.
  4. Activates your projects, and tells you of any policy conflict: where two
     organizations' policies list the same repository, the most recently updated
     policy collects it.
  5. Points those agents' telemetry at terma's local relay, and runs the relay in
     the background (--relay-service off: started on demand instead).
  6. Writes the agents' machine-wide hooks, so a session in a repository a policy
     lists is collected for its project, and nothing anywhere else. git's
     configuration is not touched: where a policy asks for commit stamping, the
     first agent session in such a repository installs three hooks in its own
     .git/hooks, chaining to any hook already there. Nothing is written into a
     repository's working tree or committed files.

Run it again any time: it reuses a working sign-in, refreshes your organizations and
projects, offers the projects ticked before, and --relay-addr moves the relay
off a port another program holds.

With TERMA_API_KEY set to a project server key (Ingest permission), setup signs in with
the key instead, with no browser: it sets up the key's own project, so --org and --project
take only that organization's and project's ids. Nothing else needs TERMA_API_KEY
afterwards, but setup itself does: run it again with the key set, or with a new key to
rotate it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return app.runSetup(cmd, f) },
	}
	cmd.Flags().StringVar(&f.harnesses, "harness", "", "comma-separated agents to record ("+strings.Join(app.availableAgentNames(), ", ")+"); default: a picker with the detected agents ticked")
	cmd.Flags().StringVar(&f.org, "org", "", "limit setup to one organization, by name or id (default: all of your organizations)")
	cmd.Flags().BoolVar(&f.noBrowser, "no-browser", false, "print the sign-in URL instead of opening a browser")
	cmd.Flags().BoolVarP(&f.assumeYes, "yes", "y", false, "skip the browser prompt and agent picker; record the agents detected on this machine")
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
	}
	wasInsecure := config.InsecureStorage(app.dir)
	if cfg.APIKey == "" {
		if err := config.UpdateFile(app.dir, func(file *config.File) { file.InsecureStorage = f.insecureStorage }); err != nil {
			return err
		}
	}

	ui := newSetupUI(out, f.verbose)
	ui.title, ui.warnTitle = "Setup complete", "Almost done. Finish the steps marked !"
	recorded := false
	project := ""
	var chosenOrg *organization
	var disc *setupDiscovery
	sp := app.startSpinner(cmd.ErrOrStderr())
	defer sp.Stop()
	phase := func(text string) {
		if !f.verbose && !f.desktopGrant {
			sp.Start(text)
		}
	}
	steps := setup.Steps{
		SignIn: func(ctx context.Context, cfg *config.Config) (*config.Config, error) {
			var err error
			if f.desktopGrant {
				cfg, chosenOrg, err = app.signInWithGrant(cmd, cfg, parseOrgRef(f.org).ID)
			} else {
				opts := signInOptions{org: parseOrgRef(f.org), noBrowser: f.noBrowser, pauseBeforeBrowser: !f.assumeYes, keychainOut: stopFirst{sp, cmd.ErrOrStderr()}}
				var cred *auth.Credential
				cred, err = app.signIn(cmd, cfg, opts)
				if err == nil {
					cfg, err = app.loadConfig()
				}
				if err == nil {
					disc, err = app.discoverSetup(ctx, cmd, cfg, cred, opts.org, cfg.ProjectID)
				}
				if err == nil {
					cfg, err = app.loadConfig()
				}
			}
			if err == nil {
				fmt.Fprintln(out)
				ui.Summary("Signed in", signedInSummary(cfg, disc))
				reportCredentialStore(ui, cfg, f.insecureStorage)
				var keychainOut io.Writer = stopFirst{sp, cmd.ErrOrStderr()}
				if f.desktopGrant {
					keychainOut = nil
				}
				app.settleSecrets(ui, cfg, f.insecureStorage, keychainOut)
			} else {
				_ = config.UpdateFile(app.dir, func(file *config.File) { file.InsecureStorage = wasInsecure })
				_ = auth.Relocate(app.dir)
			}
			return cfg, err
		},
		ChooseProjects: func(context.Context) error {
			if disc == nil || disc.stub {
				return nil
			}
			return app.chooseSetupProjects(cmd, disc, f.assumeYes)
		},
		ChooseAgents: func(ctx context.Context, _ *config.Config) ([]string, error) {
			names, err := app.chooseHarnesses(cmd, f)
			if err == nil {
				err = app.relayRefusal(ctx, names)
			}
			if err != nil {
				return nil, err
			}
			phase("Applying project policies…")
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
			pol, name, err := app.setupProjects(cmd, cfg, chosenOrg, disc, f, ui)
			project = name
			return pol, err
		},
		ConnectRelay: func(ctx context.Context, names []string) error {
			phase("Starting the relay…")
			if f.relayAddr != "" {
				if err := app.moveRelay(f.relayAddr); err != nil {
					return err
				}
			}
			err := app.connectMachineRelay(ctx, names, f.relayService, relayReport{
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
				then:   ui.Then,
				detail: ui.Detail(),
			})
			if err != nil {
				ui.drop("Agents")
			}
			return err
		},
		MachineHooks: func(_ context.Context, names []string) error {
			phase("Writing agent hooks…")
			ro, err := app.globalMode().Apply(names, func(what string) { ui.OK("Machine", what) },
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
			return app.setupStatusLine(stopFirst{sp, cmd.ErrOrStderr()}, ui, names)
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
		app.useServerKey(&steps, ui, parseOrgRef(f.org), &project, f.insecureStorage)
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
