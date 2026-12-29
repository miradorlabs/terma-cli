package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

const (
	deferredConvergePasses = 3
	refusedFor             = 7 * 24 * time.Hour
)

type supervisedOutcome struct {
	state       string
	exit        int
	lastError   string
	fingerprint string
	passes      int
	idle        bool
	hourly      bool
}

func decideSupervisedOutcome(sum history.Summary, uploadErr error, yielded bool, prev backfillmeta.Status, prevFound bool, gen uint64) supervisedOutcome {
	out := classifySupervisedOutcome(sum, uploadErr, yielded, prev, prevFound, gen, false)
	return withDroppedWarning(out, sum, prev, prevFound, gen)
}

func withDroppedWarning(out supervisedOutcome, sum history.Summary, prev backfillmeta.Status, prevFound bool, gen uint64) supervisedOutcome {
	if sum.SkippedSegments[history.SkipRecordTooLarge] > 0 || sum.SkippedSessions[history.SkipRecordTooLarge] > 0 || prevFound && prev.Generation == gen && prev.HasDropsSince(gen) {
		if out.state == backfillmeta.StateComplete {
			out.state = backfillmeta.StateCompleteWithIssues
		}
		out.lastError = strings.TrimSpace(backfillmeta.DroppedWarning + " " + out.lastError)
	}
	return out
}

func classifySupervisedOutcome(sum history.Summary, uploadErr error, yielded bool, prev backfillmeta.Status, prevFound bool, gen uint64, allowActive bool) supervisedOutcome {
	sameGen := prevFound && prev.Generation == gen
	keep := supervisedOutcome{}
	if sameGen {
		keep.fingerprint, keep.passes = prev.DeferredFingerprint, prev.DeferredPasses
	}
	switch {
	case yielded || errors.Is(uploadErr, history.ErrYielded):
		keep.state, keep.exit = backfillmeta.StateYielded, ExitYielded
		return keep
	case errors.Is(uploadErr, errDiscoveryHome):
		return supervisedOutcome{state: backfillmeta.StateCompleteWithIssues, idle: true, exit: ExitIncomplete, lastError: uploadErr.Error()}
	case uploadErr != nil:
		keep.state, keep.exit, keep.lastError = supervisedErrorState(uploadErr), supervisedErrorExit(uploadErr), uploadErr.Error()
		return keep
	case sum.Interrupted:
		keep.state, keep.exit = backfillmeta.StateRetryBackoff, ExitIncomplete
		return keep
	}
	refusal, refused := firstRefusedIssue(sum)
	since, known := prev.RefusedSince()
	if known = known && sameGen; refused && !known {
		since, known = time.Now(), true
		keep.fingerprint, keep.passes = backfillmeta.RefusedFingerprint(since), 0
	}
	if reason, ok := firstRetryableIssue(sum); ok {
		keep.state, keep.exit, keep.lastError = backfillmeta.StateRetryBackoff, ExitIncomplete, reason
		return keep
	}
	if refused && time.Since(since) < refusedFor {
		return supervisedOutcome{state: backfillmeta.StateDeferredRetry, exit: ExitRetryDeferred, lastError: refusal, fingerprint: keep.fingerprint, hourly: true}
	}
	if known && !refused {
		keep.fingerprint, keep.passes = "", 0
	}
	active := sum.SkippedSessions[history.SkipActive] > 0
	unreadable := sum.SkippedSessions[history.SkipUnreadable] > 0 || sum.UnreadableRoots > 0 || sum.RetryableDiscoveryBlocked > 0
	if (!active || allowActive) && !unreadable {
		out := supervisedOutcome{state: backfillmeta.StateComplete, idle: true}
		if hasNewHistoryFailures(sum) || sameGen && prev.SessionsFailed > 0 {
			out.state, out.lastError = backfillmeta.StateCompleteWithIssues, firstIssue(sum)
		}
		if refused {
			out.state, out.lastError, out.fingerprint = backfillmeta.StateCompleteWithIssues, refusal, keep.fingerprint
		}
		return out
	}
	if !unreadable {
		keep.state, keep.exit, keep.lastError = backfillmeta.StateDeferredRetry, ExitRetryDeferred, refusal
		return keep
	}
	fp, detail := deferredFingerprint(sum), deferredDetail(sum)
	if refused {
		fp, detail = keep.fingerprint, refusal
	}
	passes := 1
	if sameGen && sum.SentSessions == 0 && prev.DeferredFingerprint == fp {
		passes = prev.DeferredPasses + 1
	}
	if !active && passes >= deferredConvergePasses {
		return supervisedOutcome{state: backfillmeta.StateCompleteWithIssues, lastError: detail, fingerprint: fp, passes: passes, idle: true}
	}
	return supervisedOutcome{state: backfillmeta.StateDeferredRetry, exit: ExitRetryDeferred, lastError: detail, fingerprint: fp, passes: passes}
}

func supervisedErrorState(err error) string {
	switch supervisedErrorExit(err) {
	case ExitSignedOut, ExitNotSetUp, ExitAccountMismatch:
		return backfillmeta.StatePausedAuth
	}
	return backfillmeta.StateRetryBackoff
}

func supervisedErrorExit(err error) int {
	if he, ok := errors.AsType[*historyError](err); ok {
		return he.exit
	}
	if _, ok := errors.AsType[*history.AccountChangedError](err); ok {
		return ExitAccountMismatch
	}
	if _, ok := errors.AsType[*history.SignInLostError](err); ok {
		return ExitSignedOut
	}
	if _, ok := errors.AsType[*history.SignInRetiredError](err); ok {
		return ExitSignedOut
	}
	return ExitIncomplete
}

func firstRetryableIssue(sum history.Summary) (string, bool) {
	for _, issue := range sum.ProjectIssues {
		if issue.Retryable {
			return issue.ProjectLabel + ": " + issue.Reason, true
		}
	}
	return "", false
}

func firstRefusedIssue(sum history.Summary) (string, bool) {
	for _, issue := range sum.ProjectIssues {
		if issue.Refused {
			return issue.ProjectLabel + ": " + issue.Reason, true
		}
	}
	return "", false
}

func firstIssue(sum history.Summary) string {
	if len(sum.ProjectIssues) > 0 {
		return sum.ProjectIssues[0].ProjectLabel + ": " + sum.ProjectIssues[0].Reason
	}
	if n := countFailed(sum); n > 0 {
		return fmt.Sprintf("%d session(s) could not be uploaded", n)
	}
	return ""
}

func deferredFingerprint(sum history.Summary) string {
	var lines []string
	for _, it := range sum.DeferredItems {
		if it.Kind == history.SkipActive {
			continue
		}
		lines = append(lines, it.Kind+"\x00"+it.SourceSystem+"\x00"+it.ID)
	}
	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("counts\x00%d\x00%d\x00%d", sum.SkippedSessions[history.SkipUnreadable], sum.UnreadableRoots, sum.RetryableDiscoveryBlocked))
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	h := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h[:])
}

func deferredDetail(sum history.Summary) string {
	var parts []string
	if n := sum.SkippedSessions[history.SkipUnreadable]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d unreadable session(s)", n))
	}
	if sum.UnreadableRoots > 0 {
		parts = append(parts, fmt.Sprintf("%d unreadable agent folder(s)", sum.UnreadableRoots))
	}
	if sum.RetryableDiscoveryBlocked > 0 {
		parts = append(parts, fmt.Sprintf("%d session part(s) waiting on a project", sum.RetryableDiscoveryBlocked))
	}
	return "could not upload " + strings.Join(parts, ", ")
}

func uploadStatusOutcome(sum history.Summary, err error, prev backfillmeta.Status) (done, issues bool) {
	found := prev.Generation != 0
	out := classifySupervisedOutcome(sum, err, false, prev, found, prev.Generation, true)
	if !found && out.state == backfillmeta.StateDeferredRetry {
		return true, true
	}
	out = withDroppedWarning(out, sum, prev, found, prev.Generation)
	return out.idle, out.state == backfillmeta.StateCompleteWithIssues
}
