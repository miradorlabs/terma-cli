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
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/setup"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

type setupFlags struct {
	harnesses string
	// org is --org: the organization to sign into, by name or id; "" asks among several.
	org       string
	noBrowser bool
	assumeYes bool
	// relayService is --relay-service: "on", "off", or "" to keep the recorded choice.
	relayService string
	// relayAddr is --relay-addr: a loopback address to move the relay to, "" to keep it.
	relayAddr string
	// managedConfig is --managed-config's directory for the managed hooks, which
	// call terma at managedTerma.
	managedConfig string
	managedTerma  string
	verbose       bool
	// insecureStorage is --insecure-storage: credentials in plain-text files, not the keychain.
	insecureStorage bool
	// desktopGrant is the hidden --desktop-grant: Terma Desktop signs this CLI in over
	// stdin and stdout (signInWithGrant), for the --org and --team it names.
	desktopGrant bool
}

func (app *App) newSetupCommand() *cobra.Command {
	var f setupFlags
	cmd := &cobra.Command{
		Use: "setup",
		// login was its own command; onboarding emails already sent say `terma login`.
		Aliases: []string{"login"},
		Short:   "Sign in, load your organizations and teams, choose coding agents, and write hooks",
		Long: `Gets this machine ready to use terma, once per developer:

  1. Signs you in (a browser handoff; --no-browser prints the URL instead).
  2. Fetches your organizations, teams, and collection policies, and asks which of
     your organizations' teams to send to (--org or --team narrows setup to one).
     With only a personal organization, there is nothing to ask.
  3. Records which coding agents you work with.
  4. Activates your teams, and tells you of any policy conflict: where two
     organizations' policies list the same repository, the most recently updated
     policy collects it.
  5. Points those agents' telemetry at terma's local relay, and runs the relay in
     the background (--relay-service off: started on demand instead).
  6. Writes the agents' machine-wide hooks, so a session in a repository a policy
     lists is collected for its team, and nothing anywhere else. git's
     configuration is not touched: where a policy asks for commit stamping, the
     first agent session in such a repository installs three hooks in its own
     .git/hooks, chaining to any hook already there. Nothing is written into a
     repository's working tree or committed files.

Run it again any time: it reuses a working sign-in, refreshes your organizations and
teams, offers the teams ticked before, and --relay-addr moves the relay
off a port another program holds.

With TERMA_API_KEY set to a team server key (Ingest permission), setup signs in with
the key instead, with no browser: it sets up the key's own team, so --org and --team
take only that organization's and team's ids. Nothing else needs TERMA_API_KEY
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
	// Hidden like auth and hook: Terma Desktop runs it, people do not.
	cmd.Flags().BoolVar(&f.desktopGrant, "desktop-grant", false, "sign in with a code Terma Desktop writes on stdin (with -y, --org and --team ids)")
	_ = cmd.Flags().MarkHidden("desktop-grant")
	return cmd
}

func (app *App) runSetup(cmd *cobra.Command, f setupFlags) error {
	out := cmd.OutOrStdout()
	if f.desktopGrant {
		if err := app.checkDesktopGrant(f); err != nil {
			return err
		}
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
	// Under --desktop-grant, stdout's first line is the grant's: the header goes to stderr.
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
	// Sign-in places secrets by it, and later writes follow; a failed sign-in restores it. A
	// server key's setup records it only when it keeps the key (keepServerKey).
	wasInsecure := config.InsecureStorage(app.dir)
	if cfg.APIKey == "" {
		if err := config.UpdateFile(app.dir, func(file *config.File) { file.InsecureStorage = f.insecureStorage }); err != nil {
			return err
		}
	}

	ui := newSetupUI(out, f.verbose)
	ui.title, ui.warnTitle = "Setup complete", "Almost done. Finish the steps marked !"
	recorded := false
	team := ""
	var chosenOrg *organization
	var disc *setupDiscovery
	// From the agent picker to the summary, a spinner says which step setup is on; --verbose
	// prints each step instead, and Terma Desktop drives --desktop-grant.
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
				opts := signInOptions{org: parseOrgRef(f.org), noBrowser: f.noBrowser, pauseBeforeBrowser: !f.assumeYes}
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
				app.settleSecrets(ui, cfg, f.insecureStorage)
			} else {
				// A stored session it reused was already saved under the storage being tried.
				_ = config.UpdateFile(app.dir, func(file *config.File) { file.InsecureStorage = wasInsecure })
				_ = auth.Relocate(app.dir)
			}
			return cfg, err
		},
		ChooseTeams: func(context.Context) error {
			if disc == nil || disc.stub {
				return nil
			}
			return app.chooseSetupTeams(cmd, disc, f.assumeYes)
		},
		// A machine-level preference, not a connection. An agent that would refuse the relay
		// stops setup here, before the choice is recorded or any exporter changes.
		ChooseAgents: func(ctx context.Context, _ *config.Config) ([]string, error) {
			names, err := app.chooseHarnesses(cmd, f)
			if err == nil {
				err = app.relayRefusal(ctx, names)
			}
			if err != nil {
				return nil, err
			}
			phase("Applying team policies…")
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
		SetupTeams: func(_ context.Context, cfg *config.Config) (config.Policy, error) {
			pol, name, err := app.setupTeams(cmd, cfg, chosenOrg, disc, f, ui)
			team = name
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
				// An agent the relay refused (one too old, say) was not set up after all.
				ui.drop("Agents")
			}
			return err
		},
		MachineHooks: func(_ context.Context, names []string) error {
			phase("Writing agent hooks…")
			err := app.globalMode().Apply(names, func(what string) { ui.OK("Machine", what) },
				func(what string) { ui.Summary("Machine", what) }, ui.Then)
			if err == nil {
				app.setupStatusLine(stopFirst{sp, cmd.ErrOrStderr()}, ui, names)
			}
			return err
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
		app.useServerKey(&steps, ui, parseOrgRef(f.org), &team, f.insecureStorage)
	}
	res, err := setup.Run(cmd.Context(), cfg, steps)
	sp.Stop()
	// A team picker left after the agents were recorded is still a cancellation, but not
	// one that recorded nothing.
	if errors.Is(err, errCancelled) {
		switch {
		case team != "":
			fmt.Fprintf(out, "Cancelled; your chosen agents and initial team (%s) stay recorded. Run `terma setup` again to finish.\n", team)
		case recorded:
			fmt.Fprintln(out, "Cancelled before a team was selected; the agents above stay recorded.")
		default:
			fmt.Fprintln(out, "Cancelled. Nothing was recorded.")
		}
		return nil
	}
	if failure, ok := errors.AsType[*auth.GrantError](err); ok && f.desktopGrant {
		return writeGrantFailure(out, cmd.ErrOrStderr(), failure)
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

// reportUpdates says how this installation gets new releases.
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
		return // a development build: nothing to tell a developer trying it
	}
	ui.Summary("Updates", updatesSummary(install, p.Auto))
}

// stopFirst stops a spinner before anything is written to its stream, so the two never
// share a line; the next step's text starts it again.
type stopFirst struct {
	sp progressSpinner
	w  io.Writer
}

func (s stopFirst) Write(b []byte) (int, error) {
	s.sp.Stop()
	return s.w.Write(b)
}
