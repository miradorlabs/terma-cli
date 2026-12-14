package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func TestHistoryRetryDeadlineSurvivesCanceledWorker(t *testing.T) {
	dir := t.TempDir()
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
	if !errors.Is(s.deferRetry(history.PauseStateThrottled, time.Hour), context.Canceled) || ctx.Err() == nil {
		t.Fatal("worker continued")
	}
	_ = s.deferRetry(history.PauseStateOffline, time.Second)
	if err := s.finish(ctx, store, history.Summary{}, ctx.Err()); err != nil {
		t.Fatal(err)
	}
	if code, _ := exitCodeOf(s.result(ctx.Err())); code != ExitIncomplete {
		t.Errorf("exit=%v", code)
	}
	loaded, found, err := backfillmeta.LoadJob(dir, job.Account, job.Profile)
	if err != nil || !found || loaded.DesiredState != backfillmeta.DesiredRunning || loaded.NextAttemptAt.Before(before.Add(time.Hour)) || loaded.WaitState != backfillmeta.StateThrottled {
		t.Fatal("lost longer wait or marked job idle")
	}
}

func TestDroppedRecordsSurviveRetryAndResumeOnlyWithinJob(t *testing.T) {
	dir := t.TempDir()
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
	_ = s.deferRetry(history.PauseStateThrottled, time.Hour)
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
