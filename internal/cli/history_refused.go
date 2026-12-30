package cli

import (
	"cmp"
	"maps"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

const (
	refusedFor   = 7 * 24 * time.Hour
	refusedRetry = time.Hour
)

func refusals(before map[string]backfillmeta.Refusal, sum history.Summary, complete bool, now time.Time) map[string]backfillmeta.Refusal {
	skipped := sum.SkippedSessions[history.SkipActive] + sum.SkippedSessions[history.SkipUnreadable] + sum.UnreadableRoots + sum.RetryableDiscoveryBlocked
	after := map[string]backfillmeta.Refusal{}
	for id, old := range before {
		if (!complete || skipped > 0) && !slices.Contains(sum.Accepted, id) {
			after[id] = old
		}
	}
	for _, issue := range sum.ProjectIssues {
		old, known := before[issue.EnrollmentID]
		switch {
		case !issue.RefusedAt.IsZero():
			if !known {
				old.Since = issue.RefusedAt.UTC()
			}
			after[issue.EnrollmentID] = backfillmeta.Refusal{Since: old.Since, Reason: issue.ProjectLabel + ": " + issue.Reason}
		case known && (issue.Retryable || expired(old, now)):
			after[issue.EnrollmentID] = old
		default:
			delete(after, issue.EnrollmentID)
		}
	}
	return after
}

func expired(r backfillmeta.Refusal, now time.Time) bool { return now.Sub(r.Since) >= refusedFor }

func givenUp(refused map[string]backfillmeta.Refusal, now time.Time) map[string]string {
	reasons := map[string]string{}
	for id, r := range refused {
		if expired(r, now) {
			reasons[id] = "it refused uploads for a week"
		}
	}
	return reasons
}

func lastRefusal(refused map[string]backfillmeta.Refusal) string {
	if len(refused) == 0 {
		return ""
	}
	return slices.MaxFunc(slices.Collect(maps.Values(refused)), func(a, b backfillmeta.Refusal) int {
		return cmp.Or(a.Since.Compare(b.Since), strings.Compare(a.Reason, b.Reason))
	}).Reason
}

func (s *supervisedRun) uploadStatusOutcome(sum history.Summary, err error, prev backfillmeta.Status) (done, issues bool) {
	done, issues = uploadStatusOutcome(sum, err, prev)
	now := time.Now()
	refused := refusals(s.job.Refused, sum, err == nil, now)
	return done && (err != nil || len(refused) == len(givenUp(refused, now))), issues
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
	reason, stopped := lastRefusal(job.Refused), len(givenUp(job.Refused, time.Now()))
	if reason == "" {
		return nil
	}
	h := &doctor.History{Reason: reason, Waiting: len(job.Refused) - stopped, Stopped: stopped, Restart: historyUploadCommand(job)}
	if job.NextAttemptAt.After(time.Now()) {
		h.NextAttempt = job.NextAttemptAt
	}
	return h
}

func historyUploadCommand(job backfillmeta.Job) string {
	args := []string{"terma", "history", "upload", "--background", "--profile", shellWord(job.Profile)}
	add := func(flag, value, standard string) {
		if value != "" && value != standard {
			args = append(args, flag, shellWord(value))
		}
	}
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

func shellWord(value string) string {
	safe := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-/:,@+", r)
	}
	switch {
	case value != "" && !strings.ContainsFunc(value, func(r rune) bool { return !safe(r) }):
		return value
	case runtime.GOOS == "windows":
		return `"` + value + `"`
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
