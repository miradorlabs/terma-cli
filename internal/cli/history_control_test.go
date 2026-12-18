package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func noBackfillRelay(t *testing.T) {
	t.Helper()
	testApp.startBackfillRelay = func(context.Context) bool { return false }
	testApp.lowPriority = func() error { return nil }
	testApp.supervisedYield = func() <-chan struct{} { return make(chan struct{}) }
	t.Cleanup(func() {
		testApp.startBackfillRelay, testApp.lowPriority, testApp.supervisedYield = nil, nil, nil
	})
}

func TestHistoryHiddenFlags(t *testing.T) {
	cmd := testApp.newHistoryUploadCommand()
	for _, name := range []string{"supervised", "expect-account", "job-gen"} {
		if f := cmd.Flags().Lookup(name); f == nil || !f.Hidden {
			t.Errorf("--%s is missing or listed in --help", name)
		}
	}
	for _, name := range []string{"max-rate", "offline-wait", "background"} {
		if f := cmd.Flags().Lookup(name); f == nil || f.Hidden {
			t.Errorf("--%s is missing or hidden", name)
		}
	}
	out, _, err := termaRun{}.exec(t, "history", "upload", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"--supervised", "--expect-account", "--job-gen", "terma relay"} {
		if strings.Contains(out, banned) {
			t.Errorf("upload --help names %q", banned)
		}
	}
	for _, sub := range []string{"status", "pause", "resume"} {
		if _, _, err := (termaRun{}).exec(t, "history", sub, "--help"); err != nil {
			t.Errorf("history %s --help: %v", sub, err)
		}
	}
}

func TestHistorySinceAllAndBounds(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for _, spec := range []string{"all", "ALL", " All "} {
		got, err := parseHistorySince(spec, now)
		if err != nil || !got.IsZero() {
			t.Errorf("parseHistorySince(%q) = %v, %v; want every session", spec, got, err)
		}
	}
	if _, err := parseHistorySince("36500d", now); err != nil {
		t.Errorf("36500d: %v", err)
	}
	for _, spec := range []string{"200000d", "36501d", "9999999999d", "900000h"} {
		if _, err := parseHistorySince(spec, now); err == nil {
			t.Errorf("parseHistorySince(%q) accepted a window past the maximum", spec)
		}
	}
}

func TestHistoryStreamSinceAllStartLine(t *testing.T) {
	var buf strings.Builder
	s := newHistoryStream(context.Background(), &buf, nil)
	s.start(false, time.Time{}, time.Hour, historyStreamAccount{Env: "dev"}, testApp.agents, nil)
	s.close()
	var start map[string]any
	if err := json.Unmarshal([]byte(buf.String()), &start); err != nil {
		t.Fatal(err)
	}
	if start["since"] != "0001-01-01T00:00:00Z" || start["since_all"] != true {
		t.Fatalf("start = %v, want since 0001-01-01T00:00:00Z and since_all", start)
	}
	buf.Reset()
	s = newHistoryStream(context.Background(), &buf, nil)
	s.start(false, time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC), time.Hour, historyStreamAccount{Env: "dev"}, testApp.agents, nil)
	s.close()
	if strings.Contains(buf.String(), "since_all") {
		t.Fatalf("a bounded window names since_all: %s", buf.String())
	}
}

func manyFailures(n int, previously bool, base time.Time) []history.FailedSession {
	out := make([]history.FailedSession, n)
	for i := range out {
		out[i] = history.FailedSession{
			EnrollmentID: "enr-a", ProjectID: "project-a", ProjectLabel: "acme/repo-a", SourceSystem: "agentx",
			SessionID: fmt.Sprintf("s-%v-%06d", previously, i), Reason: strings.Repeat("é", 200),
			Previously: previously, FailedAt: base.Add(time.Duration(i) * time.Second),
		}
	}
	return out
}

func TestHistoryStreamSummaryStaysUnderTwoMiB(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sum := history.Summary{SentSessions: 1}
	sum.Failed = append(manyFailures(12000, true, base), manyFailures(12000, false, base)...)
	for i := range 3000 {
		sum.ProjectIssues = append(sum.ProjectIssues, history.ProjectIssue{EnrollmentID: "e" + strconv.Itoa(i), ProjectLabel: "p", Reason: strings.Repeat("x", 500)})
	}
	line := budgetStreamSummary(historyStreamSummary{Type: historyLineSummary, Summary: sum}, maxSummaryLineBytes)
	b, err := encodeStreamLine(line)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > maxSummaryLineBytes {
		t.Fatalf("summary line = %d bytes, want <= %d", len(b), maxSummaryLineBytes)
	}
	if line.FailedTruncated == 0 {
		t.Fatal("trimmed failures are not counted in failed_truncated")
	}
	var decoded struct {
		Type    string          `json:"type"`
		Summary history.Summary `json:"summary"`
	}
	if err := json.Unmarshal(b, &decoded); err != nil || decoded.Type != historyLineSummary {
		t.Fatalf("the trimmed line does not decode as a summary: %v", err)
	}
	if len(sum.Failed) != 24000 {
		t.Fatal("budgeting changed the caller's summary")
	}
}

func TestHistoryStreamSummaryTrimsCarriedFailuresFirst(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sum := history.Summary{Failed: append(manyFailures(40, true, base), manyFailures(5, false, base)...)}
	small := historyStreamSummary{Type: historyLineSummary, Summary: history.Summary{Failed: manyFailures(5, false, base)}}
	budget := summaryLineSize(small) + 2000
	line := budgetStreamSummary(historyStreamSummary{Type: historyLineSummary, Summary: sum}, budget)
	if summaryLineSize(line) > budget {
		t.Fatalf("line = %d bytes over a %d budget", summaryLineSize(line), budget)
	}
	news := 0
	for _, f := range line.Summary.Failed {
		if !f.Previously {
			news++
		}
	}
	if news != 5 {
		t.Fatalf("kept %d new failures, want all 5 kept while carried ones are trimmed", news)
	}
	if untouched := budgetStreamSummary(small, maxSummaryLineBytes); untouched.FailedTruncated != 0 || len(untouched.Summary.Failed) != 5 {
		t.Fatal("a small summary was trimmed")
	}
}

func TestDecideSupervisedOutcome(t *testing.T) {
	unreadable := history.Summary{SkippedSessions: map[string]int{history.SkipUnreadable: 1},
		DeferredItems: []history.DeferredItem{{Kind: history.SkipUnreadable, SourceSystem: "agentx", ID: "s1"}}}
	fp := deferredFingerprint(unreadable)
	cases := []struct {
		name      string
		sum       history.Summary
		err       error
		prev      backfillmeta.Status
		found     bool
		wantExit  int
		wantState string
		wantIdle  bool
		active    bool
		passes    int
	}{
		{name: "interrupted", sum: history.Summary{Interrupted: true}, wantExit: ExitIncomplete, wantState: backfillmeta.StateRetryBackoff},
		{name: "discovery home", err: errDiscoveryHome, wantState: backfillmeta.StateCompleteWithIssues, wantIdle: true, wantExit: ExitIncomplete},
		{name: "dropped records", sum: history.Summary{SkippedSegments: map[string]int{history.SkipRecordTooLarge: 1}}, wantState: backfillmeta.StateCompleteWithIssues, wantIdle: true},
		{name: "active and unreadable", sum: history.Summary{SkippedSessions: map[string]int{history.SkipActive: 1, history.SkipUnreadable: 1}}, wantState: backfillmeta.StateDeferredRetry, wantExit: ExitRetryDeferred, passes: 1},
		{name: "complete", wantState: backfillmeta.StateComplete, wantIdle: true},
		{name: "terminal issue completes with issues", sum: history.Summary{ProjectIssues: []history.ProjectIssue{{Reason: "forbidden"}}}, wantState: backfillmeta.StateCompleteWithIssues, wantIdle: true},
		{name: "retryable issue", sum: history.Summary{ProjectIssues: []history.ProjectIssue{{Reason: "503", Retryable: true}}}, wantExit: ExitIncomplete, wantState: backfillmeta.StateRetryBackoff},
		{name: "active only never converges", active: true, sum: history.Summary{SkippedSessions: map[string]int{history.SkipActive: 2}}, prev: backfillmeta.Status{Generation: 1, DeferredPasses: 9}, found: true, wantExit: ExitRetryDeferred, wantState: backfillmeta.StateDeferredRetry, passes: 9},
		{name: "first unreadable pass", sum: unreadable, wantExit: ExitRetryDeferred, wantState: backfillmeta.StateDeferredRetry, passes: 1},
		{name: "second unchanged pass", sum: unreadable, prev: backfillmeta.Status{Generation: 1, DeferredFingerprint: fp, DeferredPasses: 1}, found: true, wantExit: ExitRetryDeferred, wantState: backfillmeta.StateDeferredRetry, passes: 2},
		{name: "third unchanged pass converges", sum: unreadable, prev: backfillmeta.Status{Generation: 1, DeferredFingerprint: fp, DeferredPasses: 2}, found: true, wantState: backfillmeta.StateCompleteWithIssues, wantIdle: true, passes: 3},
		{name: "new generation resets", sum: unreadable, prev: backfillmeta.Status{Generation: 0, DeferredFingerprint: fp, DeferredPasses: 2}, found: true, wantExit: ExitRetryDeferred, wantState: backfillmeta.StateDeferredRetry, passes: 1},
		{name: "changed fingerprint resets", sum: unreadable, prev: backfillmeta.Status{Generation: 1, DeferredFingerprint: "other", DeferredPasses: 2}, found: true, wantExit: ExitRetryDeferred, wantState: backfillmeta.StateDeferredRetry, passes: 1},
		{name: "sign-in lost pauses", err: &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: errors.New("signed out")}, wantExit: ExitSignedOut, wantState: backfillmeta.StatePausedAuth},
		{name: "mid-run sign-in lost pauses", err: &history.SignInLostError{Err: errors.New("signed out")}, wantExit: ExitSignedOut, wantState: backfillmeta.StatePausedAuth},
		{name: "mid-run sign-in retired pauses", err: &history.SignInRetiredError{}, wantExit: ExitSignedOut, wantState: backfillmeta.StatePausedAuth},
		{name: "account changed pauses", err: &history.AccountChangedError{Err: errors.New("x")}, wantExit: ExitAccountMismatch, wantState: backfillmeta.StatePausedAuth},
		{name: "other error backs off", err: errors.New("disk full"), wantExit: ExitIncomplete, wantState: backfillmeta.StateRetryBackoff},
		{name: "yield", err: history.ErrYielded, wantExit: ExitYielded, wantState: backfillmeta.StateYielded},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := decideSupervisedOutcome(c.sum, c.err, false, c.prev, c.found, 1)
			prev := c.prev
			if !c.found || prev.Generation != 1 {
				prev = backfillmeta.Status{Generation: 1}
			}
			done, issues := uploadStatusOutcome(c.sum, c.err, prev)
			if done != (c.wantIdle || c.active) || issues != (c.wantState == backfillmeta.StateCompleteWithIssues) {
				t.Errorf("finished=%t with_issues=%t", done, issues)
			}
			if got.exit != c.wantExit || got.state != c.wantState || got.idle != c.wantIdle || got.passes != c.passes {
				t.Fatalf("outcome = %+v, want exit %d state %s idle %v passes %d", got, c.wantExit, c.wantState, c.wantIdle, c.passes)
			}
		})
	}
	sent := unreadable
	sent.SentSessions = 1
	if got := decideSupervisedOutcome(sent, nil, false, backfillmeta.Status{Generation: 1, DeferredFingerprint: fp, DeferredPasses: 2}, true, 1); got.passes != 1 || got.idle {
		t.Fatalf("a pass that uploaded sessions = %+v, want the count reset", got)
	}
}

func TestHistoryBackgroundQueuesAJobAndNamesOnlyPrimaryCommands(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	earliest := time.Now().Add(-90 * 24 * time.Hour)
	out, errOut, err := termaRun{}.exec(t, "history", "upload", "--background", "--since", "90d", "--max-rate", "2Mbps")
	if err != nil {
		t.Fatalf("--background: %v\n%s%s", err, out, errOut)
	}
	if strings.Contains(out, "terma relay") || !strings.Contains(out, "terma setup") || !strings.Contains(out, "terma history upload") {
		t.Errorf("hint = %q, want only primary commands", out)
	}
	job, found, err := backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("job = %v %v", found, err)
	}
	cutoff, parseErr := time.Parse(time.RFC3339Nano, job.DesiredSince)
	if job.Generation != 1 || job.DesiredState != backfillmeta.DesiredRunning || parseErr != nil || cutoff.Before(earliest) || cutoff.After(time.Now().Add(-90*24*time.Hour)) || job.MaxRate != "2Mbps" || job.Environment == "" {
		t.Fatalf("job = %+v", job)
	}
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background"); err != nil {
		t.Fatal(err)
	}
	job, _, _ = backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
	if job.Generation != 2 || job.DesiredSince != "all" {
		t.Fatalf("re-queued job = %+v, want generation 2 with since all", job)
	}
	if fx.receivedBy("project-a")+fx.receivedBy("project-b") != 0 {
		t.Error("queueing a background upload sent sessions")
	}
	for _, bad := range [][]string{{"--json-stream"}, {"--dry-run"}} {
		if _, _, err := (termaRun{}).exec(t, append([]string{"history", "upload", "--background"}, bad...)...); err == nil {
			t.Errorf("--background %v was accepted", bad)
		}
	}
}

func TestHistoryPauseResumeAndStatus(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	out, _, err := termaRun{}.exec(t, "history", "pause")
	if err != nil || !strings.Contains(out, "No background upload") {
		t.Fatalf("pause without a job = %q, %v", out, err)
	}
	if backfillmeta.JobExists(fx.stateDir, fx.account, config.DefaultProfile) {
		t.Fatal("pause created a job")
	}
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background"); err != nil {
		t.Fatal(err)
	}
	if out, _, err = (termaRun{}).exec(t, "history", "pause"); err != nil || !strings.Contains(out, "terma history resume") {
		t.Fatalf("pause = %q, %v", out, err)
	}
	job, _, _ := backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
	if job.DesiredState != backfillmeta.DesiredPaused || job.Generation != 2 {
		t.Fatalf("paused job = %+v", job)
	}
	out, _, err = termaRun{}.exec(t, "history", "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var st historyBackfillStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !st.Queued || st.State != backfillmeta.StatePaused || st.WorkerAlive {
		t.Fatalf("status = %+v", st)
	}
	if _, _, err = (termaRun{}).exec(t, "history", "resume"); err != nil {
		t.Fatal(err)
	}
	job, _, _ = backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
	if job.DesiredState != backfillmeta.DesiredRunning || job.Generation != 3 {
		t.Fatalf("resumed job = %+v", job)
	}
	if out, _, err = (termaRun{}).exec(t, "history", "status"); err != nil || !strings.Contains(out, "Background upload for profile") {
		t.Fatalf("status = %q, %v", out, err)
	}
}

func TestSupervisedWorkerChecksItsJobBeforeAnythingElse(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	run := func(args ...string) int {
		t.Helper()
		_, _, err := termaRun{}.exec(t, append([]string{"history", "upload", "--background", "--supervised"}, args...)...)
		if err == nil {
			return 0
		}
		code, ok := exitCodeOf(err)
		if !ok {
			t.Fatalf("supervised run: %v", err)
		}
		return code
	}
	if got := run("--expect-account", fx.account, "--job-gen", "1"); got != ExitNotSetUp {
		t.Errorf("no job: exit %d, want %d", got, ExitNotSetUp)
	}
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background"); err != nil {
		t.Fatal(err)
	}
	if got := run("--expect-account", "someone-else", "--job-gen", "1"); got != ExitAccountMismatch {
		t.Errorf("wrong account: exit %d, want %d", got, ExitAccountMismatch)
	}
	if got := run("--expect-account", fx.account, "--job-gen", "7"); got != ExitYielded {
		t.Errorf("stale generation: exit %d, want %d", got, ExitYielded)
	}
	if fx.receivedBy("project-a")+fx.receivedBy("project-b") != 0 {
		t.Fatal("a rejected worker sent sessions")
	}
	if got := run("--expect-account", fx.account, "--job-gen", "1"); got != 0 {
		t.Errorf("current job: exit %d, want 0", got)
	}
	if fx.receivedBy("project-a") != 1 || fx.receivedBy("project-b") != 1 {
		t.Errorf("the supervised worker sent project-a=%d project-b=%d, want 1 each", fx.receivedBy("project-a"), fx.receivedBy("project-b"))
	}
}

func TestSupervisedMissingCallerNeverUsesTheRelaysRelativeRoot(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	t.Chdir(filepath.Dir(fx.codexDir))
	t.Setenv("CODEX_HOME", filepath.Base(fx.codexDir))
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--harness", "codex"); err != nil {
		t.Fatal(err)
	}
	job, err := backfillmeta.UpdateJob(fx.stateDir, fx.account, config.DefaultProfile, func(j *backfillmeta.Job, _ bool) error {
		j.DiscoveryCwd = filepath.Join(t.TempDir(), "gone")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = termaRun{}.exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", strconv.FormatUint(job.Generation, 10))
	if fx.receivedBy("project-b") != 0 {
		t.Fatal("the worker uploaded the relay's unrelated session")
	}
	if code, ok := exitCodeOf(err); !ok || code != ExitIncomplete {
		t.Fatalf("worker error = %v, want exit %d", err, ExitIncomplete)
	}
	st, err := testApp.historyBackfillStatus(t.Context())
	if err != nil || st.State != backfillmeta.StateRetryBackoff || !strings.Contains(st.LastError, "original folder") {
		t.Fatalf("worker status = %+v, %v", st, err)
	}
}

func TestSupervisedResultMapsExitCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		set  int
		want int
	}{
		{"yielded", history.ErrYielded, 0, ExitYielded},
		{"signed out", &historyError{exit: ExitSignedOut, err: errors.New("x")}, 0, ExitSignedOut},
		{"account changed", &history.AccountChangedError{Err: errors.New("x")}, 0, ExitAccountMismatch},
		{"upload running", &historyError{exit: ExitUploadRunning, err: history.ErrUploadRunning}, 0, ExitUploadRunning},
		{"deferred", nil, ExitRetryDeferred, ExitRetryDeferred},
		{"incomplete", nil, ExitIncomplete, ExitIncomplete},
		{"complete", nil, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &supervisedRun{app: testApp, exit: c.set, exitSet: true}
			err := s.result(c.err)
			got := 0
			if err != nil {
				code, ok := exitCodeOf(err)
				if !ok {
					t.Fatalf("result = %v, want an exit code", err)
				}
				got = code
			}
			if got != c.want {
				t.Fatalf("exit = %d, want %d", got, c.want)
			}
		})
	}
}

func TestSupervisedEarlyFailuresUseSupervisedExitCodes(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background"); err != nil {
		t.Fatal(err)
	}
	run := func(gen uint64) int {
		t.Helper()
		_, _, err := termaRun{}.exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", strconv.FormatUint(gen, 10))
		if err == nil {
			return 0
		}
		code, ok := exitCodeOf(err)
		if !ok {
			t.Fatalf("supervised run returned %v without an exit code", err)
		}
		return code
	}
	job, err := backfillmeta.UpdateJob(fx.stateDir, fx.account, config.DefaultProfile, func(j *backfillmeta.Job, _ bool) error {
		j.ExpectUser = "someone-else"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := run(job.Generation); got != ExitAccountMismatch {
		t.Errorf("queued expect-user for another person: exit %d, want %d", got, ExitAccountMismatch)
	}
	job, err = backfillmeta.UpdateJob(fx.stateDir, fx.account, config.DefaultProfile, func(j *backfillmeta.Job, _ bool) error {
		j.ExpectUser = ""
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	path, err := routing.StatePath(fx.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".gone"); err != nil {
		t.Fatal(err)
	}
	if got := run(job.Generation); got != ExitNotSetUp {
		t.Errorf("missing routing state: exit %d, want %d", got, ExitNotSetUp)
	}
	if fx.receivedBy("project-a")+fx.receivedBy("project-b") != 0 {
		t.Error("a worker that failed its preflight sent sessions")
	}
}

func TestDiscoveryEnvReproducesTheCallersEnvironment(t *testing.T) {
	t.Setenv("TERMA_TEST_ROOT_SET", "rel/dir")
	t.Setenv("TERMA_TEST_ROOT_UNSET", "")
	env := captureDiscoveryEnv([]string{"TERMA_TEST_ROOT_SET", "TERMA_TEST_ROOT_UNSET"})
	if v := env["TERMA_TEST_ROOT_SET"]; v != "rel/dir" {
		t.Errorf("captured relative root = %q, want it kept as the caller wrote it", v)
	}
	if v, ok := env["TERMA_TEST_ROOT_UNSET"]; !ok || v != "" {
		t.Errorf("unset key captured as %q (present %v), want recorded as unset", v, ok)
	}
	t.Setenv("TERMA_TEST_ROOT_UNSET", "/relay/own/root")
	t.Setenv("TERMA_TEST_ROOT_OLDJOB", "/relay/other")
	t.Setenv("TERMA_TEST_ROOT_NOTALLOWED", "/keep")
	applyDiscoveryEnv(map[string]string{"TERMA_TEST_ROOT_SET": "/abs/root", "TERMA_TEST_ROOT_UNSET": "", "TERMA_TEST_ROOT_NOTALLOWED": "/changed"},
		[]string{"TERMA_TEST_ROOT_SET", "TERMA_TEST_ROOT_UNSET", "TERMA_TEST_ROOT_OLDJOB"})
	if v := os.Getenv("TERMA_TEST_ROOT_SET"); v != "/abs/root" {
		t.Errorf("set key = %q", v)
	}
	for _, k := range []string{"TERMA_TEST_ROOT_UNSET", "TERMA_TEST_ROOT_OLDJOB"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Errorf("%s = %q inherited from the relay, want unset", k, v)
		}
	}
	if v := os.Getenv("TERMA_TEST_ROOT_NOTALLOWED"); v != "/keep" {
		t.Errorf("a key outside the reported list changed to %q", v)
	}
}

func TestDiscoveryJobResolvesRelativeRootsLikeTheForeground(t *testing.T) {
	caller := t.TempDir()
	other := t.TempDir()
	t.Chdir(caller)
	t.Setenv("OPENCODE_DB", "beta.db")
	t.Setenv("PI_CONFIG_DIR", ".pi-alt")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("CODEX_HOME", ".codex")
	keys := []string{"OPENCODE_DB", "PI_CONFIG_DIR", "CODEX_HOME"}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	job := backfillmeta.Job{DiscoveryHome: home, DiscoveryEnv: captureDiscoveryEnv(keys), DiscoveryCwd: wd}
	t.Chdir(other)
	t.Setenv("OPENCODE_DB", "/relay/own.db")
	t.Setenv("PI_CONFIG_DIR", "/relay/pi")
	if err := applyDiscoveryJob(job, keys, nil); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("OPENCODE_DB"); got != "beta.db" {
		t.Errorf("OPENCODE_DB = %q, want the bare name the harness resolves under its data dir", got)
	}
	if got := os.Getenv("PI_CONFIG_DIR"); got != ".pi-alt" {
		t.Errorf("PI_CONFIG_DIR = %q, want the home-relative value unchanged", got)
	}
	got, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.EvalSymlinks(caller); got != want && got != caller {
		t.Errorf("worker cwd = %q, want the caller's %q", got, caller)
	}
	t.Chdir(other)
	job.DiscoveryCwd = filepath.Join(caller, "gone")
	if err := applyDiscoveryJob(job, keys, historySources(testApp.agents, map[string]bool{"opencode": true, "omp": true})); err != nil {
		t.Fatalf("home and data relative paths should not need the original folder: %v", err)
	}
	selected := historySources(testApp.agents, map[string]bool{"codex": true})
	job.DiscoveryCwd = ""
	if err := applyDiscoveryJob(job, keys, selected); err == nil {
		t.Error("a relative history root without a recorded working directory was accepted")
	}
	job.DiscoveryEnv["CODEX_HOME"] = t.TempDir()
	if err := applyDiscoveryJob(job, keys, selected); err != nil {
		t.Fatalf("an absolute history root should not need a working directory: %v", err)
	}
}

func TestMissingDiscoveryFolderUsesEachHarnessPathRules(t *testing.T) {
	absolute := t.TempDir()
	for _, tc := range []struct {
		name, key string
		trims     bool
	}{
		{"codex", "CODEX_HOME", true},
		{"claude", "CLAUDE_CONFIG_DIR", true},
		{"copilot", "COPILOT_HOME", false},
		{"grok", "GROK_HOME", false},
	} {
		if !testApp.agents.IsSupported(tc.name) {
			continue
		}
		selected := historySources(testApp.agents, map[string]bool{tc.name: true})
		t.Setenv(tc.key, "")
		for _, value := range []string{"   ", " " + absolute + " ", " relative "} {
			home, _ := os.UserHomeDir()
			job := backfillmeta.Job{DiscoveryHome: home, DiscoveryEnv: map[string]string{tc.key: value}}
			err := applyDiscoveryJob(job, []string{tc.key}, selected)
			if wantErr := !tc.trims || value == " relative "; (err != nil) != wantErr {
				t.Errorf("%s=%q: error = %v, want error %v", tc.key, value, err, wantErr)
			}
		}
	}
	t.Setenv("PI_CODING_AGENT_DIR", absolute)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "relative")
	home, _ := os.UserHomeDir()
	for _, name := range []string{"omp", "pi"} {
		if !testApp.agents.IsSupported(name) {
			continue
		}
		selected := historySources(testApp.agents, map[string]bool{name: true})
		if err := applyDiscoveryJob(backfillmeta.Job{DiscoveryHome: home}, nil, selected); err == nil {
			t.Errorf("%s checking a relative Pi session folder needs the working directory", name)
		}
	}
}

func TestSupervisedValidityFailuresStopSending(t *testing.T) {
	t.Parallel()
	if err := supervisedValidityError(0); err != nil {
		t.Fatalf("valid job: %v", err)
	}
	if err := supervisedValidityError(ExitYielded); !errors.Is(err, history.ErrYielded) {
		t.Errorf("paused or replaced job: %v, want ErrYielded", err)
	}
	if _, ok := errors.AsType[*history.AccountChangedError](supervisedValidityError(ExitAccountMismatch)); !ok {
		t.Error("account mismatch is not an AccountChangedError")
	}
	he, ok := errors.AsType[*historyError](supervisedValidityError(ExitNotSetUp))
	if !ok || he.exit != ExitNotSetUp {
		t.Errorf("missing job: %v, want a not-set-up failure", supervisedValidityError(ExitNotSetUp))
	}
}
