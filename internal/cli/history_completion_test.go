package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func TestBackgroundControlsLeaveIdleJobAlone(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background"); err != nil {
		t.Fatal(err)
	}
	if ok, err := backfillmeta.MarkIdleIf(fx.stateDir, fx.account, config.DefaultProfile, 1); !ok || err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"pause", "resume"} {
		out, _, err := termaRun{}.exec(t, "history", verb)
		job, _, _ := backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
		if err != nil || !strings.Contains(out, "No background upload") || job.Generation != 1 || job.DesiredState != "idle" {
			t.Errorf("%s: state=%s generation=%d err=%v", verb, job.DesiredState, job.Generation, err)
		}
	}
}

func TestHistoryOutputFormatsAndTerminalError(t *testing.T) {
	newHistoryFixture(t)
	noBackfillRelay(t)
	out, _, err := termaRun{}.exec(t, "history", "status", "-o", "JSON")
	if err != nil || !json.Valid([]byte(out)) {
		t.Errorf("uppercase JSON err=%v valid=%v", err, json.Valid([]byte(out)))
	}
	if _, _, err := (termaRun{}).exec(t, "history", "status", "-o", "yaml"); err == nil {
		t.Error("silently accepted unsupported format")
	}
	out, _, err = termaRun{}.exec(t, "history", "upload", "--background", "--json-stream")
	var ev struct{ Type string }
	if err == nil || json.Unmarshal([]byte(out), &ev) != nil || ev.Type != "error" {
		t.Errorf("terminal event=%s err=%v", ev.Type, err)
	}
}

func TestActiveAndUnreadableStayScheduled(t *testing.T) {
	sum := history.Summary{SkippedSessions: map[string]int{history.SkipActive: 1, history.SkipUnreadable: 1}}
	prev := backfillmeta.Status{Generation: 1, DeferredFingerprint: deferredFingerprint(sum), DeferredPasses: 2}
	if got := decideSupervisedOutcome(sum, nil, false, prev, true, 1); got.idle || got.exit != ExitRetryDeferred {
		t.Errorf("active and unreadable: %+v", got)
	}
	sum = history.Summary{SentSessions: 1, SkippedSegments: map[string]int{history.SkipRecordTooLarge: 1}}
	if got := decideSupervisedOutcome(sum, nil, false, prev, true, 1); !got.idle || got.state != backfillmeta.StateCompleteWithIssues || got.lastError == "" {
		t.Errorf("permanent loss: %+v", got)
	}
}

func TestFailedIdleWriteIsNotSuccess(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.StateFormatFile), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	job, err := backfillmeta.UpdateJob(dir, "acc", "default", func(j *backfillmeta.Job, _ bool) error { j.DesiredState = backfillmeta.DesiredRunning; return nil })
	if err != nil {
		t.Fatal(err)
	}
	s := &supervisedRun{app: &App{stateDir: dir}, job: job, account: "acc", profile: "default"}
	store, err := history.OpenStoreForUpload(dir, "acc", "default")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := os.WriteFile(filepath.Join(filepath.Dir(store.Path()), backfillmeta.JobFile), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.finish(t.Context(), store, history.Summary{}, nil); err == nil || s.result(err) == nil {
		t.Fatal("failed to persist idle but exited successfully")
	}
}

func TestBackgroundSinceDoesNotDrift(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--since", "2h"); err != nil {
		t.Fatal(err)
	}
	job, _, _ := backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
	now := time.Now()
	start, _ := parseHistorySince(job.DesiredSince, now)
	later, _ := parseHistorySince(job.DesiredSince, now.Add(24*time.Hour))
	if !start.Equal(later) || start.Before(now.Add(-121*time.Minute)) || start.After(now.Add(-119*time.Minute)) {
		t.Fatalf("cutoff drift=%s", later.Sub(start))
	}
}

func TestQueuedJobStatusCarriesCountersOnlyAcrossResume(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	run := func(args ...string) backfillmeta.Job {
		t.Helper()
		if _, _, err := (termaRun{}).exec(t, append([]string{"history"}, args...)...); err != nil {
			t.Fatal(err)
		}
		job, ok, err := backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
		if err != nil || !ok {
			t.Fatalf("missing job, err=%v", err)
		}
		return job
	}
	status := func(want int) {
		t.Helper()
		st, err := testApp.historyBackfillStatus(t.Context())
		if err != nil || st.State != backfillmeta.StateQueued || st.WorkerAlive || st.WorkerPID != 0 || st.SessionsDone != want || st.CurrentRateBps != 0 {
			t.Fatalf("queued status=%+v err=%v, want %d sent without a worker", st, err, want)
		}
	}
	job := run("upload", "--background", "--harness", "claude", "--retry-failed")
	status(0)
	store, err := history.OpenStoreForUpload(fx.stateDir, fx.account, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	err = store.WriteBackfillStatus(t.Context(), backfillmeta.Status{Generation: job.Generation, SessionsDone: 1, State: backfillmeta.StateRunning, WorkerPID: os.Getpid(), CurrentRateBps: 500})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	status(1)
	run("pause")
	resumed := run("resume")
	if job.QueuedAt.IsZero() || !resumed.QueuedAt.Equal(job.QueuedAt) || resumed.FirstGeneration != job.Generation {
		t.Fatal("resuming moved the retry cutoff or lost the original generation")
	}
	status(1)
	replaced := run("upload", "--background", "--harness", "codex")
	if replaced.FirstGeneration != replaced.Generation || !replaced.QueuedAt.After(job.QueuedAt) {
		t.Fatal("replacement inherited the original request")
	}
	status(0)
}
