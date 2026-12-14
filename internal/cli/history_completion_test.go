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
