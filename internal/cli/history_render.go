package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
)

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

func signInInterrupted(cfg *config.Config) bool {
	cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName)
	return err == nil && cred.RefreshInterrupted(time.Now())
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
		if sum.SkippedSessions[history.SkipAlreadyHeld] > 0 {
			fmt.Fprintln(w, "already_held counts sessions your project holds in full or in part. Parts from before terma was recording them are not sent.")
		}
		if n := sum.ChangedSinceUpload; n > 0 {
			fmt.Fprintf(w, "%d of the already_done session(s) changed after their upload. What was added is not sent again; your project has it only if the agent was connected to terma at the time.\n", n)
		}
	}
	if keys := history.SortedSkipKeys(sum.SkippedSegments); len(keys) > 0 {
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, sum.SkippedSegments[k]))
		}
		fmt.Fprintf(w, "Skipped segments: %s\n", strings.Join(parts, ", "))
		if sum.SkippedSegments[history.SkipMissingCwd] > 0 {
			fmt.Fprintln(w, "missing_cwd counts parts of sessions whose working folders were unavailable and whose projects could not be verified.")
		}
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
