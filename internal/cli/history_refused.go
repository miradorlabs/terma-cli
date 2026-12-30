package cli

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

const (
	refusedFor   = 7 * 24 * time.Hour
	refusedRetry = time.Hour
)

func refusals(before map[string]backfillmeta.Refusal, issues []history.ProjectIssue, complete bool, now time.Time) map[string]backfillmeta.Refusal {
	after := map[string]backfillmeta.Refusal{}
	if !complete {
		maps.Copy(after, before)
	}
	for _, issue := range issues {
		key := cmp.Or(issue.EnrollmentID, issue.ProjectID)
		old, known := before[key]
		switch {
		case issue.Refused:
			since := now.UTC()
			if known {
				since = old.Since
			}
			after[key] = backfillmeta.Refusal{Since: since, Reason: issue.ProjectLabel + ": " + issue.Reason}
		case issue.Retryable && known:
			after[key] = old
		}
	}
	return after
}

func firstRefusal(refused map[string]backfillmeta.Refusal, now time.Time) (reason string, waiting bool) {
	if len(refused) == 0 {
		return "", false
	}
	last := slices.MaxFunc(slices.Collect(maps.Values(refused)), func(a, b backfillmeta.Refusal) int {
		return cmp.Or(a.Since.Compare(b.Since), strings.Compare(a.Reason, b.Reason))
	})
	return last.Reason, now.Sub(last.Since) < refusedFor
}

func (s *supervisedRun) uploadStatusOutcome(sum history.Summary, err error, prev backfillmeta.Status) (done, issues bool) {
	done, issues = uploadStatusOutcome(sum, err, prev)
	now := time.Now()
	_, waiting := firstRefusal(refusals(s.job.Refused, sum.ProjectIssues, err == nil, now), now)
	return done && !waiting, issues
}

func (app *App) refusedHistory() *doctor.History {
	account, profile, err := app.historyProfile()
	if err != nil {
		return nil
	}
	job, found, err := backfillmeta.LoadJob(app.stateDir, account, profile)
	if err != nil || !found {
		return nil
	}
	reason, waiting := firstRefusal(job.Refused, time.Now())
	if reason == "" {
		return nil
	}
	h := &doctor.History{Reason: reason, Others: len(job.Refused) - 1, Stopped: !waiting, Restart: app.historyUploadCommand(job)}
	if job.NextAttemptAt.After(time.Now()) {
		h.NextAttempt = job.NextAttemptAt
	}
	return h
}

func (app *App) historyUploadCommand(job backfillmeta.Job) string {
	args := []string{"terma", "history", "upload", "--background"}
	add := func(flag, value, standard string) {
		if value != "" && value != standard {
			args = append(args, flag, value)
		}
	}
	add("--profile", job.Profile, config.DefaultProfile)
	add("--since", job.DesiredSince, defaultHistorySince)
	add("--active-window", job.ActiveWindow, defaultHistoryActiveWindow)
	add("--harness", strings.Join(job.Harnesses, ","), "")
	add("--offline-wait", job.OfflineWait, defaultHistoryOfflineWait)
	add("--max-rate", job.MaxRate, "")
	add("--expect-user", job.ExpectUser, "")
	if job.RetryFailed {
		args = append(args, "--retry-failed")
	}
	return strings.Join(args, " ")
}
