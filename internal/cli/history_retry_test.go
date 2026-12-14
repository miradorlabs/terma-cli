package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func TestHistoryRetryDeadlineSurvivesCanceledWorker(t *testing.T) {
	dir := t.TempDir()
	if err := config.MarkStateReady(dir); err != nil {
		t.Fatal(err)
	}
	job, err := backfillmeta.UpdateJob(dir, "account", "default", func(j *backfillmeta.Job, _ bool) error { j.DesiredState = backfillmeta.DesiredRunning; return nil })
	if err != nil {
		t.Fatal(err)
	}
	store, err := history.OpenStoreForUpload(dir, job.Account, job.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &supervisedRun{app: &App{stateDir: dir}, job: job, account: job.Account, profile: job.Profile, cancel: cancel}
	before := time.Now()
	if !errors.Is(s.retry(history.RetryPhaseUpload).DeferRetry(history.PauseStateThrottled, time.Hour), context.Canceled) || ctx.Err() == nil {
		t.Fatal("worker continued")
	}
	_ = s.retry(history.RetryPhaseUpload).DeferRetry(history.PauseStateOffline, time.Second)
	if err := s.finish(ctx, store, history.Summary{}, ctx.Err()); err != nil {
		t.Fatal(err)
	}
	if code, _ := exitCodeOf(s.result(ctx.Err())); code != ExitYielded {
		t.Errorf("exit=%v", code)
	}
	loaded, found, err := backfillmeta.LoadJob(dir, job.Account, job.Profile)
	if err != nil || !found || loaded.DesiredState != backfillmeta.DesiredRunning || loaded.NextAttemptAt.Before(before.Add(time.Hour)) || loaded.WaitState != backfillmeta.StateThrottled {
		t.Fatal("lost longer wait or marked job idle")
	}
	if loaded.OfflineDeferrals[history.RetryPhaseUpload] != 1 {
		t.Fatal("a longer wait discarded the offline counter")
	}
}

func TestDroppedRecordsSurviveRetryAndResumeOnlyWithinJob(t *testing.T) {
	dir := t.TempDir()
	if err := config.MarkStateReady(dir); err != nil {
		t.Fatal(err)
	}
	queue := func() backfillmeta.Job {
		job, err := backfillmeta.UpdateJob(dir, "acc", "default", func(j *backfillmeta.Job, _ bool) error {
			*j = backfillmeta.Job{DesiredState: backfillmeta.DesiredRunning}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	job := queue()
	store, err := history.OpenStoreForUpload(dir, job.Account, job.Profile)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &supervisedRun{app: &App{stateDir: dir}, account: job.Account, profile: job.Profile, job: job, cancel: cancel}
	_ = s.retry(history.RetryPhaseUpload).DeferRetry(history.PauseStateThrottled, time.Hour)
	sum := history.Summary{SentSessions: 1, SkippedSegments: map[string]int{history.SkipRecordTooLarge: 1}}
	if err := s.finish(ctx, store, sum, nil); err != nil {
		t.Fatal(err)
	}
	if st, _, err := store.ReadBackfillStatus(t.Context()); err != nil || st.State != backfillmeta.StateThrottled || st.LastError != backfillmeta.DroppedWarning {
		t.Fatalf("retry status %+v err=%v", st, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{backfillmeta.DesiredPaused, backfillmeta.DesiredRunning} {
		var changed bool
		job, changed, err = backfillmeta.SetDesired(dir, job.Account, job.Profile, state)
		if err != nil || !changed {
			t.Fatalf("set %s err=%v", state, err)
		}
	}
	finish := func(job backfillmeta.Job, want string) {
		t.Helper()
		run := &supervisedRun{app: s.app, account: job.Account, profile: job.Profile, job: job}
		_, err := history.Upload(t.Context(), history.Options{StateDir: dir, Account: job.Account, Profile: job.Profile, Supervised: true, JobGeneration: job.Generation, FirstGeneration: job.FirstGeneration, OnFinish: run.finish})
		if err != nil {
			t.Fatal(err)
		}
		st, _, err := history.ReadBackfillStatus(t.Context(), dir, job.Account, job.Profile)
		if err != nil || st.State != want || (st.LastError == backfillmeta.DroppedWarning) != (want == backfillmeta.StateCompleteWithIssues) {
			t.Fatalf("final status %+v err=%v", st, err)
		}
	}
	finish(job, backfillmeta.StateCompleteWithIssues)
	finish(queue(), backfillmeta.StateComplete)
}

func TestSupervisedShortThrottleKeepsWorkerAndRechecks(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	fx.answer(func(f *historyFixture) {
		f.throttleHeld = 1
		f.throttleOTLP = 1
	})
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--harness", "codex"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", "1"); err != nil {
		t.Fatalf("worker restarted on short throttle: %v", err)
	}
	if fx.holdingsCalls() != 2 || fx.receivedBy("project-b") != 1 || time.Since(start) < 2*time.Second {
		t.Fatalf("lookups=%d uploads=%d duration=%v", fx.holdingsCalls(), fx.receivedBy("project-b"), time.Since(start))
	}
	st, err := testApp.historyBackfillStatus(t.Context())
	if err != nil || st.State != backfillmeta.StateComplete || st.Queued || !st.NextAttemptAt.IsZero() || st.WorkerPID != 0 {
		t.Fatalf("status after retries=%+v err=%v", st, err)
	}
}

func TestShortThrottleIsDurableAndYieldsToReadySibling(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	dir := fx.stateDir
	j, err := backfillmeta.UpdateJob(dir, fx.account, "active", func(j *backfillmeta.Job, _ bool) error {
		j.DesiredState = backfillmeta.DesiredRunning
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &supervisedRun{app: testApp, job: j, account: j.Account, profile: j.Profile, cancel: cancel}
	start := time.Now()
	if err := s.retry(history.RetryPhaseUpload).DeferRetry(history.PauseStateThrottled, 2*time.Second); err != nil || ctx.Err() != nil {
		t.Fatalf("single profile should wait in process: %v", err)
	}
	got, ok, err := backfillmeta.LoadJob(dir, j.Account, j.Profile)
	if err != nil || !ok || got.WaitState != backfillmeta.StateThrottled || got.NextAttemptAt.Before(start.Add(2*time.Second)) {
		t.Fatalf("short wait not saved: %+v %v", got, err)
	}
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--harness", "codex"); err != nil {
		t.Fatal(err)
	}
	release, err := backfillmeta.AcquireForeground(t.Context(), dir, j.Account, config.DefaultProfile, backfillmeta.DefaultWaits())
	if err != nil {
		t.Fatal(err)
	}
	if s.siblingReady() {
		t.Error("foreground upload counted as a runnable sibling")
	}
	release()
	sibling, ok, err := backfillmeta.LoadJob(dir, j.Account, config.DefaultProfile)
	if err != nil || !ok {
		t.Fatalf("missing sibling: %v", err)
	}
	if err := backfillmeta.SetWait(dir, sibling, backfillmeta.StatePausedAuth, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if s.siblingReady() {
		t.Error("authentication hold counted as a runnable sibling")
	}
	if err := backfillmeta.SetWait(dir, sibling, backfillmeta.StatePausedAuth, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.retry(history.RetryPhaseUpload).DeferRetry(history.PauseStateThrottled, time.Second); !errors.Is(err, context.Canceled) || ctx.Err() == nil {
		t.Fatalf("did not yield to ready sibling: %v", err)
	}
}

func TestPersistedWaitBlocksNewWorkersWithoutPreemptingTheOwner(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--harness", "codex"); err != nil {
		t.Fatal(err)
	}
	j, found, err := backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("missing job: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &supervisedRun{app: testApp, account: fx.account, profile: j.Profile, job: j, cancel: cancel}
	if err := s.retry(history.RetryPhaseUpload).DeferRetry(history.PauseStateThrottled, shortThrottleWait); err != nil || ctx.Err() != nil {
		t.Fatalf("unexpected deferral: %v", err)
	}
	if err := s.stillValid(); err != nil {
		t.Fatalf("the running worker rejected its own throttle: %v", err)
	}
	_, _, err = termaRun{}.exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", "1")
	if code, _ := exitCodeOf(err); code != ExitYielded || fx.holdingsCalls() != 0 {
		t.Fatalf("a new worker ignored the wait: %v lookups=%d", err, fx.holdingsCalls())
	}
	if _, _, err := backfillmeta.SetDesired(fx.stateDir, fx.account, j.Profile, backfillmeta.DesiredPaused); err != nil {
		t.Fatal(err)
	}
	if err := s.stillValid(); !errors.Is(err, history.ErrYielded) {
		t.Fatalf("owner ignored pause during throttle: %v", err)
	}
}

func TestOfflineDeferralsPersistPerPhaseAndJob(t *testing.T) {
	dir := t.TempDir()
	markReady(t, dir)
	queue := func() backfillmeta.Job {
		j, err := backfillmeta.UpdateJob(dir, "account", "default", func(j *backfillmeta.Job, _ bool) error {
			*j = backfillmeta.Job{DesiredState: backfillmeta.DesiredRunning, DiscoveryHome: dir, RetryFailed: true}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	job := queue()
	restart := func() *supervisedRun {
		j, found, err := backfillmeta.LoadJob(dir, job.Account, job.Profile)
		if err != nil || !found || j.DiscoveryHome != dir || !j.QueuedAt.Equal(job.QueuedAt) {
			t.Fatalf("could not restore job: found=%t err=%v", found, err)
		}
		_, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		return &supervisedRun{app: &App{stateDir: dir}, job: j, account: j.Account, profile: j.Profile, cancel: cancel}
	}
	for i := range history.MaxOfflineDeferrals + 2 {
		run := restart()
		retry := run.retry(history.RetryPhaseUpload)
		if got := retry.OfflineDeferrals(); got != min(i, history.MaxOfflineDeferrals) {
			t.Fatalf("restart %d restored %d deferrals", i, got)
		}
		run.retry(history.RetryPhaseHoldings).Recovered()
		if err := retry.DeferRetry(history.PauseStateOffline, -time.Second); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := backfillmeta.SetWait(dir, run.job, "", time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []string{backfillmeta.DesiredPaused, backfillmeta.DesiredRunning} {
		if _, changed, err := backfillmeta.SetDesired(dir, job.Account, job.Profile, state); err != nil || !changed {
			t.Fatalf("set %s: %v", state, err)
		}
	}
	run := restart()
	if run.retry(history.RetryPhaseUpload).OfflineDeferrals() != history.MaxOfflineDeferrals || run.retry(history.RetryPhaseHoldings).OfflineDeferrals() != 0 {
		t.Fatal("lost or mixed retry history after pause")
	}
	run.retry(history.RetryPhaseUpload).Recovered()
	if restart().retry(history.RetryPhaseUpload).OfflineDeferrals() != 0 {
		t.Fatal("connectivity did not clear persisted outage")
	}
	_ = run.retry(history.RetryPhaseHoldings).DeferRetry(history.PauseStateOffline, time.Minute)
	stale := restart().retry(history.RetryPhaseHoldings)
	job = queue()
	if len(restart().job.OfflineDeferrals) != 0 {
		t.Fatal("replacement job inherited an outage")
	}
	if err := restart().retry(history.RetryPhaseHoldings).DeferRetry(history.PauseStateOffline, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	stale.Recovered()
	if restart().retry(history.RetryPhaseHoldings).OfflineDeferrals() != 1 {
		t.Fatal("a previous worker cleared the replacement job's outage")
	}
}

func TestSupersededHistoryRetryYields(t *testing.T) {
	dir := t.TempDir()
	markReady(t, dir)
	job, err := backfillmeta.UpdateJob(dir, "account", "default", func(j *backfillmeta.Job, _ bool) error {
		j.DesiredState = backfillmeta.DesiredRunning
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := history.OpenStoreForUpload(dir, job.Account, job.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &supervisedRun{app: &App{stateDir: dir}, job: job, account: job.Account, profile: job.Profile, cancel: cancel}
	if _, _, err := backfillmeta.SetDesired(dir, job.Account, job.Profile, backfillmeta.DesiredPaused); err != nil {
		t.Fatal(err)
	}
	_ = s.retry(history.RetryPhaseUpload).DeferRetry(history.PauseStateThrottled, time.Minute)
	if err := s.finish(ctx, store, history.Summary{}, ctx.Err()); err != nil {
		t.Fatal(err)
	}
	if code, _ := exitCodeOf(s.result(ctx.Err())); code != ExitYielded {
		t.Fatalf("superseded job exit=%d", code)
	}
}

func TestReviewDeferredDeadlineAllowsOnlyCurrentPeers(t *testing.T) {
	dir := t.TempDir()
	markReady(t, dir)
	job, err := backfillmeta.UpdateJob(dir, "account", "default", func(j *backfillmeta.Job, _ bool) error { j.DesiredState = backfillmeta.DesiredRunning; return nil })
	if err != nil {
		t.Fatal(err)
	}
	store, err := history.OpenStoreForUpload(dir, job.Account, job.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &supervisedRun{app: &App{stateDir: dir}, job: job, account: job.Account, profile: job.Profile, cancel: cancel, independentRetry: true}
	for _, delay := range []time.Duration{time.Hour, time.Second} {
		if _, ok := errors.AsType[*history.TransientError](s.retry(history.RetryPhaseUpload).DeferRetry(history.PauseStateThrottled, delay)); !ok || ctx.Err() != nil {
			t.Fatal("peer canceled")
		}
	}
	validate := func(run *supervisedRun) int {
		_, code := s.app.validateSupervisedJob(historyUploadArgs{expectAccount: job.Account, jobGen: job.Generation, sup: run}, job.Environment, "", "", false, job.Account, job.Profile)
		return code
	}
	if validate(s) != 0 || validate(nil) != ExitYielded {
		t.Fatal("wrong worker allowed through saved wait")
	}
	sum := history.Summary{SentSessions: 1, SkippedSegments: map[string]int{history.SkipRecordTooLarge: 1}}
	if err := s.finish(ctx, store, sum, nil); err != nil {
		t.Fatal(err)
	}
	st, _, err := store.ReadBackfillStatus(ctx)
	if err != nil || st.State != backfillmeta.StateThrottled || st.LastError != backfillmeta.DroppedWarning {
		t.Fatalf("retry status %+v err=%v", st, err)
	}
	if err := backfillmeta.SetWait(dir, job, history.PauseStateOffline, time.Now().Add(2*time.Hour)); err != nil || validate(s) != ExitYielded {
		t.Fatal("external deadline ignored", err)
	}
}
