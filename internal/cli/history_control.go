package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	defaultHistoryOfflineWait = "10m"
	pauseSettleWait           = 2 * time.Second
	backfillRelayStartWait    = 5 * time.Second
)

func registerHistoryExtraFlags(cmd *cobra.Command, args *historyUploadArgs) {
	f := cmd.Flags()
	f.StringVar(&args.maxRate, "max-rate", "", "cap upload speed (e.g. 8Mbps, 500Kbps, 2MB/s, or unlimited); default 8Mbps, or 2Mbps with --background")
	f.StringVar(&args.offlineWait, "offline-wait", defaultHistoryOfflineWait, "keep waiting this long for the network to come back before stopping (e.g. 10m or 1h)")
	f.BoolVar(&args.background, "background", false, "hand the upload to terma's background service and return; check it with terma history status")
	f.BoolVar(&args.supervised, "supervised", false, "run as the background service's upload worker")
	f.StringVar(&args.expectAccount, "expect-account", "", "the account the background upload was queued for")
	f.Uint64Var(&args.jobGen, "job-gen", 0, "the background upload request this worker serves")
	for _, name := range []string{"supervised", "expect-account", "job-gen"} {
		_ = f.MarkHidden(name)
	}
}

func parseHistoryOfflineWait(spec string) (time.Duration, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return 0, nil
	}
	d, err := parseHistoryActiveWindow(s)
	if err != nil {
		return 0, fmt.Errorf("invalid --offline-wait %q: use whole units like 10m, 1h or 0", spec)
	}
	return d, nil
}

func (app *App) acquireForegroundLock(ctx context.Context, account, profile string) (func(), error) {
	waits := backfillmeta.DefaultWaits()
	if app.historyWaits != nil {
		waits = *app.historyWaits
	}
	release, err := backfillmeta.AcquireForeground(ctx, app.stateDir, account, profile, waits)
	if errors.Is(err, backfillmeta.ErrBusy) {
		return nil, history.ErrUploadRunning
	}
	return release, err
}

func (app *App) enqueueBackgroundUpload(cmd *cobra.Command, args historyUploadArgs, jsonStream bool) error {
	if jsonStream || args.dryRun {
		return historyUsageError(cmd, jsonStream, errors.New("--background hands the upload off and returns; leave out --json-stream and --dry-run"))
	}
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"} {
		if os.Getenv(name) != "" {
			return fmt.Errorf("%s is set, so every folder would read as that repository; unset it and run `terma history upload --background` again", name)
		}
	}
	now := time.Now()
	since, err := parseHistorySince(args.since, now)
	if err != nil {
		return err
	}
	full := fullHistorySelection(args.since, since, now)
	if !since.IsZero() {
		args.since = since.UTC().Format(time.RFC3339Nano)
	}
	if _, err := parseHistoryActiveWindow(args.activeWindow); err != nil {
		return err
	}
	if _, err := parseHistoryOfflineWait(args.offlineWait); err != nil {
		return err
	}
	chosen, err := app.historyHarnesses(cmd, args.harnesses)
	if err != nil {
		return err
	}
	if !app.stateReady() {
		return &historyError{code: historyErrNotSetUp, exit: ExitNotSetUp, err: errTornDown}
	}
	cfg, err := app.loadConfig()
	if err != nil {
		return err
	}
	if _, err := resolveHistoryRates(args.maxRate, *cfg, true); err != nil {
		return err
	}
	lane := app.profileLane(cfg)
	serverKey := cfg.ServerKeySignIn || lane == sendas.NoPersonLane
	if !serverKey {
		if err := checkStreamSignIn(cfg.Dir, cfg.ProfileName); err != nil {
			return err
		}
	}
	expectUser, err := expectedUserFlag(cmd, args.expectUser)
	if err != nil {
		return err
	}
	if err := checkExpectedUser(lane, cfg.AuthURL, cfg.Environment, expectUser); err != nil {
		return err
	}
	if _, err := backfillmeta.Root(app.stateDir, lane, cfg.ProfileName); err != nil {
		return &historyError{code: historyErrNotSetUp, exit: ExitNotSetUp, err: fmt.Errorf("%w — run `terma setup`", err)}
	}
	names := make([]string, 0, len(chosen))
	for n := range chosen {
		names = append(names, n)
	}
	slices.Sort(names)
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return errors.New("cannot determine the home folder for background history discovery")
	}
	discoveryEnv := captureDiscoveryEnv(agents.HistoryEnvKeys(app.agents.All()))
	discoveryCwd, _ := os.Getwd()
	needsCwd := slices.ContainsFunc(historySources(app.agents, chosen), agents.HistoryNeedsCwd)
	job, err := backfillmeta.UpdateJob(app.stateDir, lane, cfg.ProfileName, func(j *backfillmeta.Job, _ bool) error {
		before := *j
		*j = backfillmeta.Job{
			Environment:      cfg.Environment,
			ExpectUser:       expectUser,
			ServerKey:        serverKey,
			ServerKeyProject: serverKeyField(serverKey, cfg.Project),
			ServerKeyAuthURL: serverKeyField(serverKey, cfg.ServerKeyAuthURL),
			DiscoveryEnv:     discoveryEnv,
			DiscoveryHome:    home,
			DiscoveryCwd:     discoveryCwd,
			DesiredState:     backfillmeta.DesiredRunning,
			DesiredSince:     args.since,
			FullWindow:       full,
			ActiveWindow:     args.activeWindow,
			RetryFailed:      args.retryFailed,
			OfflineWait:      args.offlineWait,
			Harnesses:        names,
			MaxRate:          args.maxRate,
		}
		if !jobSetupChanged(before, cfg, lane) && sameHistory(before, *j, needsCwd) {
			j.Refused.Whole = before.Refused.Whole
		}
		return nil
	})
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if !app.backfillRelay(cmd.Context()) {
		fmt.Fprintf(out, "Queued the background upload for profile %s, but terma's background service is not running, so it starts the next time it does.\n", job.Profile)
		fmt.Fprintln(out, "Run `terma setup` to keep it running, or `terma history upload` to upload now.")
		return nil
	}
	_ = daemon.NudgeBackfill(cmd.Context(), app.stateDir)
	fmt.Fprintf(out, "Queued the background upload for profile %s. It sends slowly while you work and resumes after sleep or a restart.\n", job.Profile)
	fmt.Fprintln(out, "Check it with `terma history status`; stop it with `terma history pause`.")
	return nil
}

func serverKeyField(serverKey bool, v string) string {
	if !serverKey {
		return ""
	}
	return v
}

func (app *App) backfillRelay(ctx context.Context) bool {
	if app.startBackfillRelay != nil {
		return app.startBackfillRelay(ctx)
	}
	dir, err := daemon.Dir(app.stateDir)
	if err != nil {
		return false
	}
	if daemon.Running(dir) {
		return true
	}
	if _, installed := daemon.ServiceInstalled(app.stateDir); installed && daemon.StartService(ctx, app.stateDir) == nil {
		if awaitRelay(ctx, dir) {
			return true
		}
	}
	if app.spawnRelay != nil {
		app.spawnRelay("", app.stateDir, app.version)
	}
	return daemon.Running(dir)
}

func awaitRelay(ctx context.Context, dir string) bool {
	deadline := time.Now().Add(backfillRelayStartWait)
	for !daemon.Running(dir) {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

func (app *App) historyConfig() (*config.Config, error) {
	if !app.stateReady() {
		return nil, &historyError{code: historyErrNotSetUp, exit: ExitNotSetUp, err: errTornDown}
	}
	return app.loadConfig()
}

func (app *App) newHistoryPauseCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "pause",
		Short: "Pause the background history upload",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.setBackfillDesired(cmd, backfillmeta.DesiredPaused)
		},
	}
}

func (app *App) newHistoryResumeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "resume",
		Short: "Resume the paused background history upload",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.setBackfillDesired(cmd, backfillmeta.DesiredRunning)
		},
	}
}

func (app *App) setBackfillDesired(cmd *cobra.Command, state string) error {
	cfg, err := app.historyConfig()
	if err != nil {
		return err
	}
	account, profile := app.profileLane(cfg), cfg.ProfileName
	out := cmd.OutOrStdout()
	if _, err := backfillmeta.Root(app.stateDir, account, profile); err != nil {
		return &historyError{code: historyErrNotSetUp, exit: ExitNotSetUp, err: fmt.Errorf("%w — run `terma setup`", err)}
	}
	job, found, err := backfillmeta.SetDesired(app.stateDir, account, profile, state, func(j backfillmeta.Job) bool {
		return !jobSetupChanged(j, cfg, account)
	})
	if err != nil {
		return err
	}
	if !found {
		fmt.Fprintln(out, "No background upload is queued for this profile; start one with `terma history upload --background`.")
		return nil
	}
	running := false
	if state == backfillmeta.DesiredRunning {
		running = app.backfillRelay(cmd.Context())
	}
	_ = daemon.NudgeBackfill(cmd.Context(), app.stateDir)
	if state == backfillmeta.DesiredPaused {
		deadline := time.Now().Add(pauseSettleWait)
		for backfillmeta.LockBusy(app.stateDir, account, profile) && !backfillmeta.IntentBusy(app.stateDir, account, profile) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		fmt.Fprintf(out, "Paused the background upload for profile %s; resume it with `terma history resume`.\n", job.Profile)
		return nil
	}
	if !running {
		fmt.Fprintf(out, "Resumed the background upload for profile %s; it starts the next time terma's background service runs (run `terma setup` to keep it running).\n", job.Profile)
		return nil
	}
	fmt.Fprintf(out, "Resumed the background upload for profile %s.\n", job.Profile)
	return nil
}
