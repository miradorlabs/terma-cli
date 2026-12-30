package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	termaproject "github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/skillinstall"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
	"github.com/miradorlabs/terma-cli/internal/ui/spinner"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

type globalFlags struct {
	profile   string
	env       string
	apiURL    string
	authURL   string
	appURL    string
	otlpURL   string
	projectID string
	output    string
}

func (app *App) NewRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "terma",
		Short: "Attribute AI coding spend to the sessions, files, and commits that produced it",
		Long: `terma connects your coding agents to Terma and stamps the commits they produce.

  terma setup      once per developer: signs you in, connects your personal
                   workspace's project, chooses your coding agents, and writes
                   machine-wide hooks. Your project's policy lists the repositories
                   it collects; nothing is written into a repository's files.
                   Run it again to repair the machine.
  terma projects   shows your project and what it collects.
  terma history    uploads past coding agent sessions to your project.
  terma doctor     verifies the whole chain end to end; every failure names its fix.
  terma update     installs the latest release and refreshes what terma installed.
  terma teardown   undoes setup on this machine (--sign-out also signs out).

Every command is safe to run again.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       app.version,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if app.dirErr == nil || worksWithoutDirs(cmd) {
				return nil
			}
			return app.dirErr
		},
		PersistentPostRun: func(cmd *cobra.Command, _ []string) {
			app.afterCommand(cmd, canPrompt())
		},
	}

	root.CompletionOptions.HiddenDefaultCmd = true

	pf := root.PersistentFlags()
	pf.StringVar(&app.flags.profile, "profile", "", "configuration profile to use")
	pf.StringVar(&app.flags.env, "env", "", "built-in environment: prod, dev, local")
	pf.StringVar(&app.flags.apiURL, "api-url", "", "Terma data API base URL")
	pf.StringVar(&app.flags.authURL, "auth-url", "", "Terma auth API base URL")
	pf.StringVar(&app.flags.appURL, "app-url", "", "Terma app base URL (used by login)")
	pf.StringVar(&app.flags.otlpURL, "otlp-url", "", "Terma OTLP ingest URL")
	for _, name := range []string{"env", "api-url", "auth-url", "app-url", "otlp-url"} {
		_ = pf.MarkHidden(name)
	}
	pf.StringVarP(&app.flags.projectID, "project", "p", "", "project override for this command (default: the project chosen at setup)")
	pf.StringVarP(&app.flags.output, "output", "o", "", "output format: table, json, yaml, csv")

	root.AddCommand(
		app.newSetupCommand(),
		app.newProjectsCommand(),
		app.newHistoryCommand(),
		app.newDoctorCommand(),
		app.newUpdateCommand(),
		app.newTeardownCommand(),
		app.newAuthCommand(),
		app.newHookCommand(),
		app.newLaunchCommand(),
		app.newRelayCommand(),
		app.newRouteCommand(),
		app.newSpoolCommand(),
		app.newVersionCommand(),
		app.newConfigCommand(),
		app.newNateCommand(),
		app.newStatusCommand(),
		app.newAgentsCommand(),
		app.newToolsCommand(),
		app.newCoachCommand(),
	)
	return root
}

func (app *App) newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "version",
		Short:  "Print the terma version",
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := app.loadConfig()
			env := ""
			if err == nil && cfg.Environment != config.EnvProd {
				env = " (" + cfg.Environment + ")"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "terma %s%s\n", app.version, env)
			return nil
		},
	}
}

func (app *App) notSignedIn() string {
	if auth.HasLegacySignIns(app.dir) {
		return signInAfterUpdate + "."
	}
	return "not signed in. Run `terma setup`."
}

func (app *App) tellSignInAfterUpdate(cmd *cobra.Command, interactive bool) {
	if !app.humanFacing(cmd, interactive) || slices.Contains([]string{"setup", "teardown", "doctor"}, cmd.Name()) ||
		!auth.HasLegacySignIns(app.dir) {
		return
	}
	cfg, err := app.loadConfig()
	if err != nil || cfg.ServerKeySignIn {
		return
	}
	if _, err := auth.LoadIdentity(app.dir, cfg.ProfileName); errors.Is(err, auth.ErrNotLoggedIn) {
		fmt.Fprintln(cmd.ErrOrStderr(), "Note: "+signInAfterUpdate+".")
	}
}

func (app *App) afterCommand(cmd *cobra.Command, interactive bool) {
	app.tellSignInAfterUpdate(cmd, interactive)
	app.printUpdateNotice(cmd)
	app.tellHookApprovals(cmd, interactive)
}

func (app *App) tellHookApprovals(cmd *cobra.Command, interactive bool) {
	if app.humanFacing(cmd, interactive) && cmd.Name() != "teardown" {
		app.printHookApprovals(cmd.ErrOrStderr())
	}
}

func (app *App) printUpdateNotice(cmd *cobra.Command) {
	if !app.automaticUpdatesAllowed(cmd, canPrompt()) {
		return
	}
	if line := selfupdate.TellUpdated(app.stateDir); line != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), line)
	}
	app.refreshAfterUpgrade(cmd.Context(), cmd.ErrOrStderr())
	exe, err := os.Executable()
	if err != nil {
		return
	}
	app.updateClient().Maintain(cmd.Context(), app.dir, app.stateDir, exe, cmd.ErrOrStderr())
}

func (app *App) automaticUpdatesAllowed(cmd *cobra.Command, interactive bool) bool {
	return app.humanFacing(cmd, interactive) && !selfupdate.OptedOut(os.Getenv)
}

func (app *App) humanFacing(cmd *cobra.Command, interactive bool) bool {
	if !interactive || (app.flags.output != "" && app.flags.output != "table") {
		return false
	}
	for _, name := range []string{"dry-run", "print-config", "json", "json-stream"} {
		if f := cmd.Flags().Lookup(name); f != nil && f.Value.String() == "true" {
			return false
		}
	}
	for c := cmd; c != nil; c = c.Parent() {
		switch c.Name() {
		case "agents", "auth", "auth-header", "hook", "launch", "spool", "tools", "update", "version", "completion", "__complete", "__completeNoDesc", "nate":
			return false
		}
	}
	return true
}

func worksWithoutDirs(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Name() == "tools" && c.Parent() == cmd.Root() {
			return true
		}
	}
	if (cmd.Name() == "launch" || cmd.Name() == "agents") && cmd.Parent() == cmd.Root() {
		return true
	}
	if cmd.Name() != "setup" || cmd.Parent() != cmd.Root() {
		return false
	}
	f := cmd.Flags().Lookup("print-config")
	return f != nil && f.Value.String() == "true"
}

func quietCommand(args []string) bool {
	return len(args) > 0 && slices.Contains([]string{"hook", "spool"}, args[0])
}

type progressSpinner interface {
	Start(text string)
	Stop()
}

type App struct {
	dir, stateDir        string
	agentsFor            func(configDir string) *agents.Registry
	agents               *agents.Registry
	version              string
	flags                globalFlags
	binDirs              func() []string
	hookExecutable       func() (string, error)
	managedRoot          string
	runUpdateStep        func(ctx context.Context, out io.Writer, argv ...string) error
	nateBinaryCandidates func() []string
	nateRemoveBinary     func(cmd *cobra.Command, path string) error
	nateSignOutTimeout   time.Duration
	spawnRelay           func(exe, stateDir, version string)
	backgroundStep       func(ctx context.Context, out io.Writer, argv ...string) error
	canAsk               func() bool
	runForm              func(*prompt.Form) ([]prompt.Item, error)
	pickOne              func(*cobra.Command, string, []pickRow, func(string) (int, error)) (int, error)
	newSpinner           func(io.Writer) progressSpinner
	binary               os.FileInfo
	binaryRead           bool
	betweenProfileReads  func()
	beforeHoldingsClient func()
	beforeChunkToken     func()
	keychainHintDelay    time.Duration
	skillInstaller       *skillinstall.Installer
	dirErr               error
	historyWaits         *backfillmeta.Waits
	startBackfillRelay   func(ctx context.Context) bool
	supervisedYield      func() <-chan struct{}
	exitProcess          func(code int)
	lowPriority          func() error
}

func New(agentsFor func(configDir string) *agents.Registry, version string) *App {
	app := &App{agentsFor: agentsFor, version: version, binDirs: doctor.WellKnownBinDirs, hookExecutable: procinfo.AbsExecutable,
		managedRoot: "/", runUpdateStep: runUpdateStep, nateRemoveBinary: removeNateBinary, spawnRelay: daemon.RespawnFrom,
		backgroundStep: runBackgroundStep,
		canAsk:         canPrompt, runForm: prompt.Run, pickOne: pick,
		newSpinner: func(w io.Writer) progressSpinner { return spinner.New(w) }, keychainHintDelay: 2 * time.Second}
	app.nateBinaryCandidates = app.installedTermaBinaries
	return app
}

func (app *App) binaryInfo() os.FileInfo {
	if !app.binaryRead {
		app.binaryRead = true
		if app.binary == nil {
			if exe, err := os.Executable(); err == nil {
				app.binary, _ = os.Stat(exe)
			}
		}
	}
	return app.binary
}

func (app *App) startSpinner(w io.Writer) progressSpinner {
	if app.newSpinner != nil {
		return app.newSpinner(w)
	}
	return spinner.New(w)
}

func (app *App) skillsInstaller() *skillinstall.Installer {
	if app.skillInstaller != nil {
		return app.skillInstaller
	}
	return &skillinstall.Installer{}
}

func (app *App) updateClient() *selfupdate.Client {
	return &selfupdate.Client{Version: app.version, Binary: app.binaryInfo()}
}

func (app *App) configure(dir, stateDir string) {
	app.dir, app.stateDir, app.agents = dir, stateDir, app.agentsFor(dir)
}

func (app *App) Execute() int {
	if authHeaderCommand(os.Args[1:]) {
		stateDir, err := config.StateDir()
		if err != nil {
			return 1
		}
		if err := writeAuthHeader(os.Stdout, stateDir); err != nil {
			if code, ok := exitCodeOf(err); ok {
				return code
			}
			return 1
		}
		return 0
	}
	dir, err := config.Dir()
	var stateDir string
	if err == nil {
		stateDir, err = config.StateDir()
	}
	if err != nil {
		if quietCommand(os.Args[1:]) {
			return 0
		}
		app.dirErr = err
		dir, stateDir = "", ""
	} else if event, rest, ok := parseFastHookArgs(os.Args[1:]); ok {
		return app.executeFastHook(dir, stateDir, event, rest)
	}
	_ = app.binaryInfo()
	app.configure(dir, stateDir)
	root := app.NewRootCommand()
	if app.dirErr != nil {
		if cmd, _, err := root.Find(os.Args[1:]); err == nil && cmd == root {
			fmt.Fprintf(style.Highlight(os.Stderr), "%s %v\n", style.For(os.Stderr).Fail("Error:"), app.dirErr)
			return 1
		}
	}

	ctx, caught, stop := signalContext()
	defer stop()

	if err := root.ExecuteContext(ctx); err != nil {
		if code, ok := exitCodeOf(err); ok {
			return code
		}
		if errors.Is(err, context.Canceled) {
			select {
			case s := <-caught:
				if s == syscall.SIGTERM {
					return 143
				}
				return 130
			default:
			}
		}
		errOut := style.Highlight(os.Stderr)
		label := style.For(os.Stderr).Fail("Error:")
		if errors.Is(err, auth.ErrSignInRetired) {
			fmt.Fprintf(errOut, "%s %v\n", label, auth.ErrSignInRetired)
			return 1
		}
		if errors.Is(err, auth.ErrNotLoggedIn) {
			fmt.Fprintf(errOut, "%s %s\n", label, app.notSignedIn())
			return 1
		}
		if wrongEnv, ok := errors.AsType[*auth.ErrWrongEnvironment](err); ok {
			fmt.Fprintf(errOut, "%s %v\n", label, wrongEnv)
			return 1
		}
		fmt.Fprintf(errOut, "%s %v\n", label, err)
		return 1
	}
	return 0
}

func signalContext() (context.Context, <-chan os.Signal, func()) {
	return signalContextFor(os.Interrupt, syscall.SIGTERM)
}

func signalContextFor(sigs ...os.Signal) (context.Context, <-chan os.Signal, func()) {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, sigs...)
	ctx, cancel := context.WithCancel(context.Background())
	caught := make(chan os.Signal, 1)
	go func() {
		select {
		case s := <-sigCh:
			caught <- s
			cancel()
			signal.Stop(sigCh)
		case <-ctx.Done():
		}
	}()
	return ctx, caught, func() {
		cancel()
		signal.Stop(sigCh)
	}
}

func (app *App) configOverrides() config.Overrides {
	return config.Overrides{
		Profile:   app.flags.profile,
		Env:       app.flags.env,
		APIURL:    app.flags.apiURL,
		AuthURL:   app.flags.authURL,
		AppURL:    app.flags.appURL,
		OTLPURL:   app.flags.otlpURL,
		ProjectID: app.flags.projectID,
	}
}

func (app *App) loadConfig() (*config.Config, error) {
	return config.Load(app.dir, app.stateDir, app.configOverrides())
}

func (app *App) resolveFormat() (output.Format, error) {
	return output.Resolve(app.flags.output)
}

func (app *App) loadProjectConfig() (*config.Config, error) {
	cfg, err := app.loadConfig()
	if err != nil {
		return nil, err
	}
	cfg.ProjectID = cmp.Or(cfg.ProjectID, cfg.Policy.ProjectID)
	return cfg, nil
}

func (app *App) newClient(cfg *config.Config) (*api.Client, error) {
	return api.New(cfg, api.Options{Version: app.version, ProjectID: cfg.ProjectID})
}

func workspaceHere(ctx context.Context) (root, gitDir string, err error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	return termaproject.Locate(ctx, cwd)
}
