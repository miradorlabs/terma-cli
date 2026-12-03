package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	defaultHistorySince        = "30d"
	defaultHistoryActiveWindow = "1h"
)

func (app *App) newHistoryCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "history",
		Short: "Upload past coding agent sessions to Terma",
		Long: `Upload past local coding agent sessions to Terma, routed through your
project's collection and content policy.`,
	}
	cmd.AddCommand(app.newHistoryUploadCommand())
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
skips sessions the project already holds, and uploads the rest tagged as
historical.

Sessions modified within the last hour (--active-window) are skipped as
still in progress. Press Ctrl-C to stop safely; running the command again
resumes unfinished sessions first.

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
			if !jsonStream {
				return app.runHistoryUpload(cmd, cmd.Context(), args, nil)
			}
			return app.runHistoryUploadStream(cmd, args)
		},
	}
	cmd.Flags().StringVar(&args.since, "since", defaultHistorySince, "include sessions modified within this window (e.g. 90d, 48h, or 2026-08-01)")
	cmd.Flags().StringVar(&args.activeWindow, "active-window", defaultHistoryActiveWindow, "skip sessions modified within this window as still in progress (whole units without decimals, e.g. 1h, 90m, 2d, or 0 for none)")
	cmd.Flags().BoolVar(&jsonStream, "json-stream", false, "print progress as JSON lines on stdout, ending with the summary or an error")
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return historyUsageError(cmd, jsonStream, err)
	})
	cmd.Flags().BoolVar(&args.dryRun, "dry-run", false, "list what would be uploaded, to which project, and its estimated size without sending or writing state")
	cmd.Flags().BoolVar(&args.retryFailed, "retry-failed", false, "try again the sessions a project rejected in an earlier run")
	cmd.Flags().StringVar(&args.expectUser, "expect-user", "", "stop before sending anything unless terma is signed in as this user id")
	cmd.Flags().StringArrayVar(&args.harnesses, "harness", nil, "only upload these agents' history (comma-separated, repeatable: "+strings.Join(app.availableAgentNames(), ", ")+"); default: all")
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
	expectUser, err := expectedUserFlag(cmd, args.expectUser)
	if err != nil {
		return err
	}
	chosen, err := app.historyHarnesses(cmd, args.harnesses)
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
	if stream != nil && !serverKey {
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

	var progress func(history.ProgressEvent)
	if stream != nil {
		account := streamAccount(cfg, lane)
		progress = func(ev history.ProgressEvent) {
			if ev.Kind == history.ProgressStart {
				stream.start(dryRun, since, activeWindow, account, app.agents, chosen)
				return
			}
			stream.progress(ev)
		}
	} else if !asJSON && !dryRun {
		errOut := cmd.ErrOrStderr()
		progress = func(ev history.ProgressEvent) {
			renderHistoryProgress(errOut, ev)
		}
	}
	keepalive, progress := historyKeepalive(uploadCtx, progress)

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
	}
	var checkSignInLost func(context.Context, string) error
	if (stream != nil || expectUser != "") && !serverKey {
		checkSignInLost = confirmSignInLost(cfg.Dir, cfg.ProfileName, cfg.AuthURL, expectUser)
	}

	sum, uploadErr := history.Upload(uploadCtx, history.Options{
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
			return app.reloadHistoryState(cfg.ProfileName, lane, laneGen, stream != nil && !serverKey, expectUser)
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
		FailOnSignInLost: stream != nil && !serverKey,
		CheckSignInLost:  checkSignInLost,
		ConsentFor:       historyConsent(app.dir, cfg.ProfileName),
		Progress:         progress,
	})

	switch {
	case stream != nil:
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

	if uploadErr != nil {
		if errors.Is(uploadErr, context.Canceled) {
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
	if !dryRun && hasNewHistoryFailures(sum) {
		return exitWith(1)
	}
	return nil
}

func hasNewHistoryFailures(sum history.Summary) bool {
	if len(sum.ProjectIssues) > 0 {
		return true
	}
	for _, f := range sum.Failed {
		if !f.Previously {
			return true
		}
	}
	return false
}

func renderHistoryProgress(w io.Writer, ev history.ProgressEvent) {
	switch ev.Kind {
	case history.ProgressHoldings:
		fmt.Fprintf(w, "Checking %s (%d session(s))...\n", ev.RouteLabel, ev.Total)
	case history.ProgressSessionDone:
		fmt.Fprintf(w, "  [%d/%d] uploaded %s:%s to %s (%d records, %s)\n",
			ev.Index, ev.Total, ev.SourceSystem, ev.SessionID, ev.RouteLabel, ev.Records, formatBytes(ev.Bytes))
	case history.ProgressSessionFailed:
		fmt.Fprintf(w, "  failed %s:%s for %s: %s\n", ev.SourceSystem, ev.SessionID, ev.RouteLabel, ev.Reason)
	case history.ProgressRouteBlocked:
		if ev.Phase != history.BlockPhaseDiscovery {
			fmt.Fprintf(w, "  skipped %s: %s\n", ev.RouteLabel, ev.Reason)
		}
	case history.ProgressRetryWait:
		if ev.RetryWait != nil {
			fmt.Fprint(w, formatRetryWaitTTY(*ev.RetryWait))
		}
	}
}

func renderHistorySummary(w io.Writer, sum history.Summary) {
	if sum.DryRun {
		fmt.Fprintln(w, "Dry run (nothing sent, no state written; server holdings check runs on upload):")
		if len(sum.Planned) == 0 {
			fmt.Fprintln(w, "  Nothing to upload.")
		} else {
			var totalSessions, totalRecords int
			var totalBytes int64
			for _, p := range sum.Planned {
				totalSessions += p.Sessions
				totalRecords += p.Records
				totalBytes += p.EstimatedBytes
				resumeNote := ""
				if p.ResumeSessions > 0 {
					resumeNote = fmt.Sprintf(", %d resuming", p.ResumeSessions)
				}
				fmt.Fprintf(w, "  %-32s %d session(s)%s, %d records, ~%s\n",
					p.ProjectLabel, p.Sessions, resumeNote, p.Records, formatBytes(p.EstimatedBytes))
			}
			fmt.Fprintf(w, "Total: %d session(s), %d records, ~%s\n", totalSessions, totalRecords, formatBytes(totalBytes))
		}
	} else {
		if sum.Interrupted {
			fmt.Fprintln(w, "Stopped early (run `terma history upload` again to resume unfinished sessions first).")
		}
		fmt.Fprintf(w, "Sent: %d session(s), %d records, %s\n", sum.SentSessions, sum.SentRecords, formatBytes(sum.SentBytes))
	}

	if keys := history.SortedSkipKeys(sum.SkippedSessions); len(keys) > 0 {
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, sum.SkippedSessions[k]))
		}
		fmt.Fprintf(w, "Skipped sessions: %s\n", strings.Join(parts, ", "))
	}
	if keys := history.SortedSkipKeys(sum.SkippedSegments); len(keys) > 0 {
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, sum.SkippedSegments[k]))
		}
		fmt.Fprintf(w, "Skipped segments: %s\n", strings.Join(parts, ", "))
	}
	if len(sum.Unreadable) > 0 {
		fmt.Fprintf(w, "Could not read: %s (sessions that may depend on them were skipped)\n", strings.Join(sum.Unreadable, ", "))
	}
	if len(sum.ProjectIssues) > 0 {
		fmt.Fprintln(w, "Project issues:")
		for _, issue := range sum.ProjectIssues {
			fmt.Fprintf(w, "  - %s (%d skipped): %s\n", issue.ProjectLabel, issue.Skipped, issue.Reason)
		}
	}
	if len(sum.Failed) > 0 {
		fmt.Fprintf(w, "Failed sessions (%d):\n", len(sum.Failed))
		for _, f := range sum.Failed {
			prev := ""
			if f.Previously {
				prev = " [previous run]"
			}
			fmt.Fprintf(w, "  - %s %s:%s%s: %s\n", f.ProjectLabel, f.SourceSystem, f.SessionID, prev, f.Reason)
		}
	}
	if len(sum.Failed) > 0 || sum.SkippedSessions[history.SkipFailedPreviously] > 0 {
		fmt.Fprintln(w, "Run `terma history upload --retry-failed` to try failed sessions again.")
	}
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
