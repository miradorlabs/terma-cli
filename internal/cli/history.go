package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const (
	defaultHistorySince        = "all"
	defaultHistoryActiveWindow = "1h"
)

func (app *App) newHistoryCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "history",
		Short: "Upload past coding agent sessions to Terma",
		Long: `Upload past local coding agent sessions to Terma, routed through your
project's collection and content policy.`,
	}
	cmd.AddCommand(app.newHistoryUploadCommand(), app.newHistoryStatusCommand(), app.newHistoryPauseCommand(), app.newHistoryResumeCommand())
	return cmd
}

func (app *App) newHistoryUploadCommand() *cobra.Command {
	var (
		args       historyUploadArgs
		jsonStream bool
	)
	cmd := &cobra.Command{
		Use:   "upload",
		Short: "Send past local sessions that your project does not already hold",
		Long: `Discovers past local coding agent sessions, splits each session by its
recorded working directory, routes each part through your project's policy,
skips sessions the project already holds, in full or in part, and uploads the
rest tagged as historical, newest first. A session is uploaded once: what is
added to it later is not sent by another upload.

By default every past session is included (--since all). Sessions modified
within the last hour (--active-window) are skipped as still in progress.
Press Ctrl-C to stop safely; running the command again resumes unfinished
sessions first. --background hands the upload to terma's background service,
which sends it slowly while you work and picks up where it left off after
sleep or a restart; see terma history status, pause and resume.

--json-stream prints one JSON object per line on stdout as the upload goes,
each with a "type": start, discover, holdings, plan (what is left to send, in
all and per project, before the first session is sent), session_start,
session_done, session_failed, session_skipped, project_blocked, summary (the
summary -o json prints), retry_wait (at least every 30 seconds while waiting
on the server), and error. The last line is always summary or error;
if error is present it is last, and fatal errors before work begins emit no
summary. Error codes and exit codes: upload_running 4, not_set_up 5,
signed_out 6, account_mismatch 7, and failed 1.

--expect-user <user_id> stops before any network call when terma is signed in
as anyone else (in --json-stream: account_mismatch, exit 7). In --json-stream,
the start line carries the signed-in account as {"user_id", "env"}.

--harness limits the upload to the named agents (repeat it or separate names
with commas; the names --harness takes in terma setup). An unknown name is
unknown_harness (exit 1) before any network call. Without it, every agent terma
reads history for is included. Each start.agents entry says whether it was
selected.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.NoArgs(cmd, args); err != nil {
				return historyUsageError(cmd, jsonStream, err)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch {
			case args.supervised:
				return app.runHistoryUploadSupervised(cmd, args)
			case args.background:
				return app.enqueueBackgroundUpload(cmd, args, jsonStream)
			case jsonStream:
				return app.runHistoryUploadStream(cmd, args)
			}
			return app.runHistoryUpload(cmd, cmd.Context(), args, nil)
		},
	}
	cmd.Flags().StringVar(&args.since, "since", defaultHistorySince, "include sessions modified within this window (e.g. all, 90d, 48h, or 2026-08-01)")
	cmd.Flags().StringVar(&args.activeWindow, "active-window", defaultHistoryActiveWindow, "skip sessions modified within this window as still in progress (whole units without decimals, e.g. 1h, 90m, 2d, or 0 for none)")
	cmd.Flags().BoolVar(&jsonStream, "json-stream", false, "print progress as JSON lines on stdout, ending with the summary or an error")
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return historyUsageError(cmd, jsonStream, err)
	})
	cmd.Flags().BoolVar(&args.dryRun, "dry-run", false, "list what would be uploaded, to which project, and its estimated size without sending or writing state")
	cmd.Flags().BoolVar(&args.retryFailed, "retry-failed", false, "try again the sessions a project rejected in an earlier run")
	cmd.Flags().StringVar(&args.expectUser, "expect-user", "", "stop before sending anything unless terma is signed in as this user id")
	cmd.Flags().StringArrayVar(&args.harnesses, "harness", nil, "only upload these agents' history (comma-separated, repeatable: "+strings.Join(app.supportedAgentNames(), ", ")+"); default: all")
	registerHistoryExtraFlags(cmd, &args)
	return cmd
}

func (app *App) runHistoryUpload(cmd *cobra.Command, uploadCtx context.Context, args historyUploadArgs, stream *historyStream) error {
	dryRun, retryFailed := args.dryRun, args.retryFailed
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"} {
		if os.Getenv(name) != "" {
			return fmt.Errorf("%s is set, so every folder would read as that repository; unset it and run `terma history upload` again", name)
		}
	}
	now := time.Now()
	since, err := parseHistorySince(args.since, now)
	if err != nil {
		return err
	}
	activeWindow, err := parseHistoryActiveWindow(args.activeWindow)
	if err != nil {
		return err
	}
	offlineWait, err := parseHistoryOfflineWait(args.offlineWait)
	if err != nil {
		return err
	}
	expectUser, err := expectedUserFlag(cmd, args.expectUser)
	if args.sup != nil {
		expectUser, err = supervisedExpectUser(args.expectUser)
	}
	if err != nil {
		return err
	}
	chosen, err := app.historyHarnessList(cmd.Flags().Changed("harness") || args.sup != nil && len(args.harnesses) > 0, args.harnesses)
	if err != nil {
		return err
	}
	asJSON := false
	if stream != nil {
		if cmd.Flags().Changed("output") || app.flags.output != "" {
			return errors.New("--json-stream prints JSON lines; leave out --output")
		}
	} else if app.flags.output != "" {
		format, err := app.resolveFormat()
		if err != nil {
			return err
		}
		switch format {
		case output.FormatJSON:
			asJSON = true
		case output.FormatTable:
		default:
			return fmt.Errorf("history upload supports table and json output, not %s", format)
		}
	}

	if !app.stateReady() {
		return &historyError{code: historyErrNotSetUp, exit: ExitNotSetUp, err: errTornDown}
	}
	cfg, err := app.loadConfig()
	if err != nil {
		return err
	}
	rates, err := resolveHistoryRates(args.maxRate, *cfg, args.sup != nil)
	if err != nil {
		return err
	}
	lane := app.profileLane(cfg)
	serverKey := cfg.ServerKeySignIn || lane == sendas.NoPersonLane
	if expectUser != "" && auth.ValidAccountKey(lane) {
		if err := checkStreamSignIn(cfg.Dir, cfg.ProfileName); err != nil {
			return err
		}
	}
	if err := checkExpectedUser(lane, cfg.AuthURL, cfg.Environment, expectUser); err != nil {
		return err
	}
	st, found, loadErr := routing.Load(app.stateDir, cfg.ProfileName)
	if stateReason, detail := routingStateProblem(st, found, loadErr, lane); stateReason != "" {
		err := fmt.Errorf("%s — run `%s`", detail, routeSetupFix(serverKey))
		switch stateReason {
		case "missing", "wrong_account", "account_unreadable":
			return &historyError{code: historyErrNotSetUp, exit: ExitNotSetUp, err: err}
		case "signed_out":
			return &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: err}
		}
		return err
	}
	if (stream != nil || args.sup != nil) && !serverKey {
		if err := checkStreamSignIn(cfg.Dir, cfg.ProfileName); err != nil {
			return err
		}
	}

	var pinned *pinnedSignIn
	if !serverKey && !dryRun {
		if pinned, err = pinHistoryCredential(cfg, lane, expectUser); err != nil {
			return err
		}
	}

	sources := historySources(app.agents, chosen)
	capturers := app.agents.With[shape.Capturer]()
	filter := relay.NewContentFilter(capturers)
	names := loadProjectNames(app.stateDir, cfg.ProfileName)
	deliv := app.delivery()
	signIn := app.signInSource(cfg)
	_, laneGen := signIn.Lane()

	var beat *streamHeartbeat
	var progress func(history.ProgressEvent)
	if stream != nil {
		account := streamAccount(cfg, lane)
		beat = &streamHeartbeat{}
		defer beat.stop()
		progress = func(ev history.ProgressEvent) {
			if ev.Kind == history.ProgressStart {
				stream.start(dryRun, since, activeWindow, account, app.agents, chosen)
				beat.begin(uploadCtx)
				return
			}
			stream.progress(ev)
		}
	} else if !asJSON && !dryRun && args.sup == nil {
		errOut, hinted := cmd.ErrOrStderr(), false
		progress = func(ev history.ProgressEvent) {
			renderHistoryProgress(errOut, ev)
			if ev.Kind == history.ProgressRetryWait && !hinted && !serverKey && signInInterrupted(cfg) {
				hinted = true
				fmt.Fprintln(errOut, "  the sign-in was interrupted, so this upload may not get through: stop it, run `terma setup`, and upload again")
			}
		}
	}
	keepalive, progress := historyKeepalive(uploadCtx, progress)
	if beat != nil {
		beat.keepalive = keepalive
	}

	holdings := &history.APIHoldingsChecker{
		Keepalive: keepalive,
		ClientFor: func(projectID string) (*api.Client, error) {
			if app.beforeHoldingsClient != nil {
				app.beforeHoldingsClient()
			}
			if serverKey {
				key, err := keystore.Get(app.dir, projectID)
				if err != nil {
					return nil, err
				}
				if key == "" {
					return nil, errors.New("no server key stored for this project")
				}
				sc := *cfg
				sc.APIKey = key
				return api.New(&sc, api.Options{Version: app.version, UserAgentPrefix: historyUserAgentPrefix})
			}
			plain := *cfg
			plain.APIKey = ""
			if pinned == nil {
				return nil, auth.ErrNotLoggedIn
			}
			held, err := pinned.credential()
			if err != nil {
				return nil, err
			}
			return api.New(&plain, api.Options{Version: app.version, ProjectID: projectID, Credential: held, UserAgentPrefix: historyUserAgentPrefix})
		},
	}

	httpClient := history.NewHTTPClient()
	defer httpClient.CloseIdleConnections()
	transport := &history.Transport{
		Version:   app.version,
		HTTP:      httpClient,
		SignIn:    signIn,
		Keepalive: keepalive,
		Compress:  true,
	}
	transport.SetRates(rates)
	supervised := args.sup != nil
	var checkSignInLost func(context.Context, string) error
	if (stream != nil || expectUser != "" || supervised) && !serverKey {
		checkSignInLost = confirmSignInLost(cfg.Dir, cfg.ProfileName, cfg.AuthURL, expectUser, supervised)
	}
	workers := history.UploadWorkers
	if rates.Workers > 0 {
		workers = rates.Workers
	}

	opts := history.Options{
		StateDir:         app.stateDir,
		Profile:          cfg.ProfileName,
		Account:          lane,
		ServerKey:        serverKey,
		ServerKeyProject: cfg.Project,
		ServerKeyAuthURL: cfg.ServerKeyAuthURL,
		AuthURL:          cfg.AuthURL,
		Version:          app.version,
		State:            st,
		ReloadState: func() (routing.State, error) {
			if supervised {
				if err := args.sup.stillValid(); err != nil {
					return routing.State{}, err
				}
			}
			return app.reloadHistoryState(cfg.ProfileName, lane, laneGen, (stream != nil || supervised) && !serverKey, expectUser)
		},
		OnOrgAccessLost: func(orgID, authURL string, epochs map[string]int64, at time.Time) {
			if serverKey || len(epochs) == 0 {
				return
			}
			committed, uerr := routing.Update(app.stateDir, cfg.ProfileName, routing.Expect{Account: lane}, func(s *routing.State) error {
				s.ApplyOrgAccessLost(orgID, authURL, epochs, at)
				return nil
			})
			if uerr == nil {
				_ = app.persistCommittedPolicies(committed)
			}
		},
		Sources:       sources,
		SourcesChosen: chosen != nil,
		Filter:        filter,
		Holdings:      holdings,
		Transport:     transport,
		EndpointFor:   func(projectID string) string { return deliv.Endpoint(cfg, projectID) },
		ServerKeyFor:  func(projectID string) (string, error) { return keystore.Get(app.dir, projectID) },
		UserIDFor: func(project routing.Project, endpoint string) string {
			u := app.selectedProjectUser(cfg, project, endpoint)
			if u != "" && auth.AccountKey(cfg.AuthURL, u) == lane {
				return u
			}
			return ""
		},
		ProjectLabel:     func(project routing.Project) string { return projectLabel(names, project) },
		Since:            since,
		ActiveWindow:     &activeWindow,
		DryRun:           dryRun,
		RetryFailed:      retryFailed,
		PlanFirst:        stream != nil,
		FailOnSignInLost: (stream != nil || supervised) && !serverKey,
		CheckSignInLost:  checkSignInLost,
		ConsentFor:       historyConsent(app.dir, cfg.ProfileName),
		Workers:          workers,
		Progress:         progress,
		OfflineWait:      offlineWait,
		AcquireLock: func() (func(), error) {
			return app.acquireForegroundLock(uploadCtx, lane, cfg.ProfileName)
		},
	}
	if pinned != nil && pinned.cred.RetiredAt.IsZero() && pinned.cred.CheckEnvironment(cfg.AuthURL) == nil {
		check := &App{dir: app.dir, stateDir: app.stateDir, flags: app.flags}
		if fullHistorySelection(args.since, since, now) || supervised && args.sup.job.FullWindow {
			opts.StatusOutcome = uploadStatusOutcome
			if chosen != nil {
				for _, src := range historySources(app.agents, nil) {
					if !chosen[src.Name()] {
						opts.OmittedSources = append(opts.OmittedSources, src)
					}
				}
			}
		}
		opts.StatusAuth = func(finish bool) (routing.State, string, error) {
			if finish && supervised {
				if err := args.sup.stillValid(); err != nil {
					return routing.State{}, "", err
				}
			}
			fresh, err := check.reloadHistoryState(cfg.ProfileName, lane, laneGen, true, expectUser)
			if err != nil || !finish {
				return fresh, signIn.historyToken(pinned.cred.AccessToken), err
			}
			current, err := auth.LoadCredential(cfg.Dir, cfg.ProfileName)
			if err != nil {
				return fresh, "", err
			}
			if current.Account() != lane || current.Generation != pinned.cred.Generation || !current.RetiredAt.IsZero() {
				return fresh, "", auth.ErrNotLoggedIn
			}
			return fresh, current.AccessToken, current.CheckEnvironment(cfg.AuthURL)
		}
	}
	if supervised {
		args.sup.apply(&opts)
		transport.Retry = args.sup.retry(history.RetryPhaseUpload)
		holdings.Retry = args.sup.retry(history.RetryPhaseHoldings)
	}
	applyHistoryWaits(opts, transport, holdings)
	sum, uploadErr := history.Upload(uploadCtx, opts)

	switch {
	case stream != nil:
		beat.stop()
		if stream.started {
			stream.summary(sum)
		}
	case asJSON:
		if err := output.Render(cmd.OutOrStdout(), output.FormatJSON, output.Table{}, sum); err != nil {
			return err
		}
	default:
		renderHistorySummary(cmd.OutOrStdout(), sum)
	}

	if supervised {
		return args.sup.result(mapHistoryUploadError(uploadErr))
	}
	if uploadErr != nil {
		return mapHistoryUploadError(uploadErr)
	}
	if !dryRun && hasNewHistoryFailures(sum) {
		return exitWith(1)
	}
	return nil
}

func mapHistoryUploadError(uploadErr error) error {
	if uploadErr == nil || errors.Is(uploadErr, context.Canceled) {
		return uploadErr
	}
	if _, ok := errors.AsType[*history.SignInRetiredError](uploadErr); ok {
		return &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: auth.ErrSignInRetired}
	}
	if lost, ok := errors.AsType[*history.SignInLostError](uploadErr); ok {
		return &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: lost}
	}
	if errors.Is(uploadErr, history.ErrUploadRunning) {
		return &historyError{code: historyErrUploadRunning, exit: ExitUploadRunning, err: uploadErr}
	}
	return uploadErr
}
