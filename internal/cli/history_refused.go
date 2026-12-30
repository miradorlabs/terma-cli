package cli

import (
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	refusedFor   = 7 * 24 * time.Hour
	refusedRetry = time.Hour
)

func refusal(before backfillmeta.Refusal, sum history.Summary, complete bool, now time.Time) (after backfillmeta.Refusal, refused bool) {
	for _, issue := range sum.ProjectIssues {
		if issue.Refused {
			if before.Since.IsZero() {
				before.Since = now.UTC()
			}
			before.Reason = issue.ProjectLabel + ": " + issue.Reason
			return before, true
		}
		complete = complete && !issue.Retryable
	}
	if complete {
		return backfillmeta.Refusal{}, false
	}
	return before, false
}

func supervisedStatusOutcome(sum history.Summary, err error, prev backfillmeta.Status) (done, issues bool) {
	done, issues = uploadStatusOutcome(sum, err, prev)
	_, refused := refusal(backfillmeta.Refusal{}, sum, true, time.Now())
	return done && !refused, issues
}

func jobSetupChanged(job backfillmeta.Job, cfg *config.Config, lane string) bool {
	serverKey := cfg.ServerKeySignIn || lane == sendas.NoPersonLane
	return job.Environment != cfg.Environment || job.ServerKey != serverKey ||
		serverKey && (job.ServerKeyProject != cfg.Project || job.ServerKeyAuthURL != cfg.ServerKeyAuthURL)
}

func (app *App) refusedHistory() *doctor.History {
	cfg, err := app.loadConfig()
	if err != nil || !app.stateReady() {
		return nil
	}
	lane := app.profileLane(cfg)
	job, found, err := backfillmeta.LoadJob(app.stateDir, lane, cfg.ProfileName)
	if err != nil || !found || job.Refused.Since.IsZero() || jobSetupChanged(job, cfg, lane) {
		return nil
	}
	return &doctor.History{Reason: job.Refused.Reason, Profile: job.Profile, Stopped: job.DesiredState == backfillmeta.DesiredPaused, NextAttempt: job.NextAttemptAt}
}
