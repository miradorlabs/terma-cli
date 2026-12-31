package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/delivery"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func (app *App) newSpoolCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "spool",
		Short:  "Manage the local event queue hooks write to",
		Hidden: true,
		Long: `Hooks never talk to the network: they append events to a local spool and exit.
The spool is delivered later — in the background after a commit or session end,
or on demand here. A backend outage costs nothing at commit time.`,
	}
	cmd.AddCommand(app.newSpoolFlushCommand(), app.newSpoolAwaitPushCommand())
	return cmd
}

func (app *App) newSpoolAwaitPushCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "await-push <record>",
		Short:  "Internal: report a push once git push has exited",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.stateReady() {
				return nil
			}
			hookrun.AwaitPush(cmd.Context(), app.pushEnv(), args[0])
			return nil
		},
	}
}

func (app *App) pushEnv() hookrun.Env {
	_, lane, rt := app.routedSnapshot(app.loadConfig)
	env := hookrun.Env{
		StateDir: app.stateDir, ConfigDir: app.dir, Spool: app.openSpool(), Flush: spawnFlush,
		Stderr: os.Stderr, Debug: os.Getenv("TERMA_DEBUG") != "", Routing: rt,
	}
	if lane == sendas.NoPersonLane {
		env.ServerKey = true
		if env.Spool != nil {
			env.Spool.BindNoPerson()
		}
	} else {
		env.Account = lane
		if env.Spool != nil {
			env.Spool.Bind(env.Account)
		}
	}
	return env
}

func (app *App) newSpoolFlushCommand() *cobra.Command {
	var force, quiet, background bool
	var minInterval time.Duration
	cmd := &cobra.Command{
		Use:   "flush",
		Short: "Deliver queued events to Terma now",
		Long: `Deliver everything queued, in batches per project. When a project refused the
last batch, it is split over a few more requests, to find the events it refuses.

The exit status distinguishes the outcomes a script needs apart:

  0  everything queued was delivered (including "nothing was queued")
  1  delivery failed for at least one project; its events stay queued and that
     project backs off on its own, while every other project's are delivered.
     An event refused while others are accepted waits an hour, and the rest of
     its project goes on
  2  nothing was attempted: an earlier failure's retry window is open (--force overrides)
  3  the pass ran but left work: events held for a sign-in, key, or until their
     project can send, or waiting out their own hour or their project's retry window (--force overrides),
     or given up on for age, disk pressure, no destination, or being unreadable

Events dropped by policy are reported but are not a failure: those a project's
policy withholds or no longer collects.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if background {
				app.flushInBackground(cmd.Context())
				return nil
			}
			res, err := app.flushSpool(cmd.Context(), force, minInterval)
			if quiet {
				return nil
			}
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if res.Skipped {
				if res.Reason == spool.SkipMinInterval {
					fmt.Fprintln(out, "Skipped: a flush ran recently (drop --min-interval to flush now).")
					return nil
				}
				fmt.Fprintf(out, "Skipped: backing off until %s after an earlier failure (use --force to retry now).\n", res.NextAttempt.Local().Format(time.Kitchen))
				return exitWith(ExitBackoff)
			}
			fix := "terma setup"
			if cfg, err := app.loadConfig(); err == nil {
				fix = app.signInFix(cfg)
			}
			delivered, undelivered := describeFlush(res, fix)
			fmt.Fprintf(out, "Flushed %s.\n", strings.Join(append([]string{delivered}, undelivered...), ", "))
			if res.Err != nil {
				return res.Err
			}
			if res.Held > 0 || res.Failed > 0 || res.Lost() {
				return exitWith(ExitIncomplete)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "ignore the failure backoff")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "never print or fail")
	cmd.Flags().BoolVar(&background, "background", false, "internal: a hook's flush, which leaves when another is already waiting to run")
	_ = cmd.Flags().MarkHidden("background")
	cmd.Flags().DurationVar(&minInterval, "min-interval", 0, "skip when a flush completed more recently than this (optional throttle for repeated invocations)")
	return cmd
}

func describeFlush(res delivery.Result, signInFix string) (delivered string, undelivered []string) {
	delivered = fmt.Sprintf("%d event%s", res.Sent, plural(res.Sent))
	if forSignIn := res.Held - res.Blocked - res.Unrouted; forSignIn > 0 {
		undelivered = append(undelivered, fmt.Sprintf("holding %d for a sign-in that may send them (run `%s`)", forSignIn, signInFix))
	}
	if res.Blocked > 0 {
		undelivered = append(undelivered, fmt.Sprintf("holding %d until their project can send again (run `terma doctor`)", res.Blocked))
	}
	if res.Unrouted > 0 {
		undelivered = append(undelivered, fmt.Sprintf("holding %d until this machine's routing state can be read (run `terma doctor`)", res.Unrouted))
	}
	if res.Failed > 0 {
		undelivered = append(undelivered, fmt.Sprintf("keeping %d queued after a failed delivery", res.Failed))
	}
	for _, f := range res.Failures {
		if !f.RetryAt.IsZero() {
			undelivered = append(undelivered, fmt.Sprintf("retrying project %s after %s", f.ProjectID, f.RetryAt.Local().Format(time.Kitchen)))
		}
	}
	for _, w := range res.Waiting {
		undelivered = append(undelivered, fmt.Sprintf("retrying project %s after %s", w.ProjectID, w.RetryAt.Local().Format(time.Kitchen)))
	}
	if res.Expired > 0 {
		undelivered = append(undelivered, fmt.Sprintf("expired %d past the spool's age limit", res.Expired))
	}
	if res.Pruned > 0 {
		undelivered = append(undelivered, fmt.Sprintf("pruned %d to stay under the size limit", res.Pruned))
	}
	if res.Unroutable > 0 {
		if res.Routed {
			undelivered = append(undelivered, fmt.Sprintf("dropped %d with no destination", res.Unroutable))
		} else {
			undelivered = append(undelivered, fmt.Sprintf("dropped %d with no project id", res.Unroutable))
		}
	}
	if res.Dropped > 0 {
		undelivered = append(undelivered, fmt.Sprintf("dropped %d unreadable", res.Dropped))
	}
	if res.Withheld > 0 {
		undelivered = append(undelivered, fmt.Sprintf("withheld %d by capture policy", res.Withheld))
	}
	if res.Discarded > 0 {
		undelivered = append(undelivered, fmt.Sprintf("dropped %d their project no longer collects", res.Discarded))
	}
	return delivered, undelivered
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (app *App) delivery() delivery.Router {
	return delivery.Router{
		ConfigDir:    app.dir,
		StateDir:     app.stateDir,
		Version:      app.version,
		OTLPPinned:   app.flags.otlpURL != "" || os.Getenv("TERMA_OTLP_URL") != "",
		EnrolledUser: app.enrolledUser,
		Consent:      app.agents.ConsentForTool,
	}
}

func (app *App) flushSpool(ctx context.Context, force bool, minInterval time.Duration) (delivery.Result, error) {
	s, err := app.sweptSpool(ctx)
	if err != nil {
		return delivery.Result{}, err
	}
	cfg, err := app.loadConfig()
	if err != nil {
		return delivery.Result{}, err
	}
	return app.deliverSpool(ctx, s, cfg, force, minInterval), nil
}

func (app *App) flushInBackground(ctx context.Context) {
	s, err := app.sweptSpool(ctx)
	if err != nil {
		return
	}
	cfg, err := app.loadConfig()
	if err != nil {
		return
	}
	signIn := storedSignIn(cfg)
	done, err := s.TakeTurn(ctx, strings.Join([]string{cfg.Dir, cfg.ProfileName, signIn, cfg.APIURL, cfg.AuthURL, cfg.OTLPURL}, "\n"))
	if err != nil || done == nil {
		return
	}
	defer done()
	if app.tornDown() {
		return
	}
	o := app.configOverrides()
	o.Profile = cfg.ProfileName
	if cfg, err = config.Load(app.dir, app.stateDir, o); err == nil && storedSignIn(cfg) == signIn {
		app.deliverSpool(ctx, s, cfg, false, 0)
	}
}

func storedSignIn(cfg *config.Config) string {
	if cfg.ServerKeySignIn {
		return cfg.ServerKeyAuthURL + " server key of " + cfg.Project
	}
	return cfg.Account
}

func (app *App) tornDown() bool { return !claim.Enabled(app.stateDir) || !app.stateReady() }

func (app *App) sweptSpool(ctx context.Context) (*spool.Spool, error) {
	if app.tornDown() {
		return nil, errTornDown
	}
	s := app.openSpool()
	if s == nil {
		return nil, errors.New("cannot open the spool directory")
	}
	env := app.pushEnv()
	env.Flush = nil
	hookrun.SweepPushes(ctx, env)
	return s, nil
}

func (app *App) deliverSpool(ctx context.Context, s *spool.Spool, cfg *config.Config, force bool, minInterval time.Duration) delivery.Result {
	r := app.delivery()
	r.SignIn = app.signInSource(cfg)
	return r.Flush(ctx, s, cfg, force, minInterval)
}

func (app *App) enrolledUser(profile string, project routing.Project, endpoint, account string) string {
	if account == "" || account == sendas.NoPersonLane {
		return ""
	}
	o := app.configOverrides()
	o.Profile = profile
	cfg, err := config.Load(app.dir, app.stateDir, o)
	if err != nil || cfg.ServerKeySignIn || !sameHost(endpoint, cfg.OTLPURL) {
		return ""
	}
	cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName)
	if err != nil || cred.CheckEnvironment(cfg.AuthURL) != nil || cred.CheckEnvironment(project.AuthURL) != nil {
		return ""
	}
	if auth.AccountKey(cred.AuthURL, cred.UserID) != account {
		return ""
	}
	return cred.UserID
}

var errTornDown = errors.New("terma is not set up on this machine; run `terma setup`")
