package cli

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const (
	refusedFor   = 7 * 24 * time.Hour
	refusedRetry = time.Hour
)

func refusal(before backfillmeta.Refusal, sum history.Summary, complete bool) (after backfillmeta.Refusal, refused bool) {
	by := map[string]string{}
	if !complete {
		maps.Copy(by, before.By)
	}
	for _, issue := range sum.ProjectIssues {
		reason, waits := before.By[issue.EnrollmentID]
		switch {
		case !issue.RefusedAt.IsZero():
			if before.Since.IsZero() {
				before.Since = issue.RefusedAt
			}
			by[issue.EnrollmentID], refused = output.SanitizeTerminal(issue.ProjectLabel+": "+issue.Reason), true
		case waits && issue.Retryable:
			by[issue.EnrollmentID] = reason
		}
	}
	if len(by) == 0 {
		return backfillmeta.Refusal{Whole: before.Whole}, false
	}
	before.By, before.Reason = by, by[slices.Min(slices.Collect(maps.Keys(by)))]
	return before, refused
}

func rejected(sum history.Summary) bool {
	return slices.ContainsFunc(sum.ProjectIssues, func(i history.ProjectIssue) bool { return i.Rejected })
}

func (s *supervisedRun) afterRefusal(out *supervisedOutcome, sum history.Summary, uploadErr error, complete bool) (after backfillmeta.Refusal, pause bool) {
	after, refused := refusal(s.job.Refused, sum, complete)
	if refused {
		after.Whole = s.whole
	}
	switch {
	case !out.idle:
		return after, false
	case uploadErr != nil, rejected(sum):
		return backfillmeta.Refusal{}, false
	case !refused:
		return after, false
	}
	out.idle, out.lastError = false, cmp.Or(out.lastError, after.Reason)
	if time.Since(after.Since) >= refusedFor {
		out.state = backfillmeta.StatePaused
		return after, true
	}
	out.state, out.exit = backfillmeta.StateDeferredRetry, ExitRetryDeferred
	return after, false
}

func (s *supervisedRun) statusOutcome(sum history.Summary, err error, prev backfillmeta.Status) (done, issues bool) {
	s.whole = true
	done, issues = uploadStatusOutcome(sum, err, prev)
	_, refused := refusal(backfillmeta.Refusal{}, sum, true)
	ends := rejected(sum) && classifySupervisedOutcome(sum, err, false, prev, true, s.job.Generation, false).idle
	return done && (!refused || ends), issues
}

func (app *App) foregroundStatusOutcome(cfg *config.Config, lane string) func(history.Summary, error, backfillmeta.Status) (done, issues bool) {
	return func(sum history.Summary, err error, prev backfillmeta.Status) (done, issues bool) {
		done, issues = uploadStatusOutcome(sum, err, prev)
		if !app.stateReady() {
			return done, issues
		}
		job, found, jobErr := backfillmeta.LoadJob(app.stateDir, lane, cfg.ProfileName)
		if jobErr != nil || found && job.Refused.Whole && !jobSetupChanged(job, cfg, lane) {
			return false, issues
		}
		return done, issues
	}
}

func sameHistory(a, b backfillmeta.Job, needsCwd bool) bool {
	return a.FullWindow == b.FullWindow && a.DiscoveryHome == b.DiscoveryHome && (!needsCwd || a.DiscoveryCwd == b.DiscoveryCwd) &&
		slices.Equal(a.Harnesses, b.Harnesses) && maps.Equal(a.DiscoveryEnv, b.DiscoveryEnv)
}

func jobSetupChanged(job backfillmeta.Job, cfg *config.Config, lane string) bool {
	serverKey := cfg.ServerKeySignIn || lane == sendas.NoPersonLane
	return job.Environment != cfg.Environment || job.ServerKey != serverKey ||
		serverKey && (job.ServerKeyProject != cfg.Project || job.ServerKeyAuthURL != cfg.ServerKeyAuthURL)
}

func (app *App) refusedHistory(cfg *config.Config) *doctor.History {
	if cfg == nil || !app.stateReady() {
		return nil
	}
	lane := app.profileLane(cfg)
	job, found, err := backfillmeta.LoadJob(app.stateDir, lane, cfg.ProfileName)
	if err != nil || !found || job.Refused.Since.IsZero() || jobSetupChanged(job, cfg, lane) {
		return nil
	}
	return &doctor.History{Reason: job.Refused.Reason, Profile: job.Profile, Stopped: job.DesiredState == backfillmeta.DesiredPaused, SignIn: job.WaitState == backfillmeta.StatePausedAuth, NextAttempt: job.NextAttemptAt}
}
