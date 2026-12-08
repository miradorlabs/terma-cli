package cli

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/history"
)

func TestHistoryUploadExitCodeAcrossAPoisonSessionsRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sum  history.Summary
		exit bool
	}{
		{"strike pauses the project", history.Summary{
			SkippedSessions: map[string]int{history.SkipSendFailed: 3},
			ProjectIssues:   []history.ProjectIssue{{Skipped: 3, Reason: "ingest returned HTTP 500 after 6 attempts (failed run 1 of 3; will be set aside after 3 failed runs)"}},
		}, true},
		{"third run sets the session aside and uploads the rest", history.Summary{
			SentSessions: 2,
			Failed:       []history.FailedSession{{SessionID: "s-01", Reason: "ingest returned HTTP 500 after 6 attempts"}},
		}, true},
		{"later run skips the set-aside session", history.Summary{
			SkippedSessions: map[string]int{history.SkipFailedPreviously: 1, history.SkipAlreadyDone: 2},
			Failed:          []history.FailedSession{{SessionID: "s-01", Reason: "ingest returned HTTP 500 after 6 attempts", Previously: true}},
		}, false},
	} {
		if got := hasNewHistoryFailures(tc.sum); got != tc.exit {
			t.Errorf("%s: exits non-zero = %v, want %v", tc.name, got, tc.exit)
		}
	}
}
