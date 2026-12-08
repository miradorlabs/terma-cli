package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type hookReader struct {
	*stubHistorySource
	after func(file agents.HistoryFile, seg int) error
}

func (s *hookReader) ReadHistory(_ context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	for i, seg := range s.segments[file.SessionID] {
		if err := emit(seg); err != nil {
			return err
		}
		if s.after != nil && opts.IncludeSupplemental {
			if err := s.after(file, i); err != nil {
				return err
			}
		}
	}
	return nil
}

func twoChunkSessions(t *testing.T, r *poisonRig, after func(file agents.HistoryFile, seg int) error) *hookReader {
	t.Helper()
	dir := t.TempDir()
	old := poisonNow.Add(-48 * time.Hour)
	for i := range r.src.files {
		f := &r.src.files[i]
		f.Path = filepath.Join(dir, f.SessionID+".jsonl")
		if err := os.WriteFile(f.Path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f.Path, old, old); err != nil {
			t.Fatal(err)
		}
		first := r.src.segments[f.SessionID][0]
		r.src.segments[f.SessionID] = append(r.src.segments[f.SessionID], makeNativeSegment("claude", f.SessionID, first.Cwd, "PROMPT_"+f.SessionID+"_PART2"+strings.Repeat("x", 300), poisonNow.Add(-49*time.Hour)))
	}
	r.opts.MaxReqBytes = 1400
	src := &hookReader{stubHistorySource: r.src, after: after}
	r.opts.Sources = []agents.HistorySource{src}
	return src
}

func TestConfirmedLocalErrorAfterTheFirstChunkFailsTheSessionOnly(t *testing.T) {
	t.Parallel()
	r := newPoisonRig(t, 7, UploadWorkers, nil)
	twoChunkSessions(t, r, func(file agents.HistoryFile, seg int) error {
		if seg == 1 && file.SessionID != "s-07" {
			return errors.New("disk read error")
		}
		return nil
	})
	sum := r.run()
	if got := newlyFailed(sum); len(got) != 6 || sum.SentSessions != 1 || len(sum.ProjectIssues) != 0 {
		t.Fatalf("newly failed %v sent=%d issues=%+v, want 6 local failures without a route stop and s-07 sent", got, sum.SentSessions, sum.ProjectIssues)
	}
	if !strings.Contains(sum.Failed[0].Reason, "disk read error") {
		t.Errorf("failed reason %q, want the local error", sum.Failed[0].Reason)
	}
	if got := r.postsFor("s-01"); got != 1 {
		t.Errorf("s-01 posts = %d, want only the first chunk", got)
	}
	if st := r.state(); len(st.Failed) != 6 || len(st.InProgress) != 0 {
		t.Fatalf("state failed=%d in progress=%d, want 6 failed and none left in progress", len(st.Failed), len(st.InProgress))
	}
}

func TestEncodeErrorOnTheSecondChunkFailsTheSessionOnly(t *testing.T) {
	t.Parallel()
	r := newPoisonRig(t, 2, UploadWorkers, nil)
	twoChunkSessions(t, r, nil)
	first := r.src.segments["s-01"][0]
	r.src.segments["s-01"][1] = makeNativeSegment("claude", "s-01", first.Cwd, "PROMPT_s-01_PART2\xff\xfe"+strings.Repeat("x", 300), poisonNow.Add(-49*time.Hour))
	sum := r.run()
	if got := newlyFailed(sum); len(got) != 1 || got[0] != "s-01" || sum.SentSessions != 1 || len(sum.ProjectIssues) != 0 {
		t.Fatalf("newly failed %v sent=%d issues=%+v, want s-01 failed on encode and s-02 sent", got, sum.SentSessions, sum.ProjectIssues)
	}
	if !strings.Contains(sum.Failed[0].Reason, "marshal") || r.postsFor("s-01") != 1 {
		t.Fatalf("reason %q after %d posts, want an encode failure after the first chunk", sum.Failed[0].Reason, r.postsFor("s-01"))
	}
}

func TestChangedOrVanishedTranscriptAfterTheFirstChunkIsSkippedNotFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(path string) error
		skip   string
	}{
		{"vanished", func(path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return fmt.Errorf("open transcript: %w", fs.ErrNotExist)
		}, SkipMissingFile},
		{"modified", func(path string) error {
			mod := poisonNow.Add(-47 * time.Hour)
			if err := os.Chtimes(path, mod, mod); err != nil {
				return err
			}
			return errors.New("short read")
		}, SkipActive},
		{"active", func(path string) error {
			if err := os.Chtimes(path, poisonNow, poisonNow); err != nil {
				return err
			}
			return errors.New("short read")
		}, SkipActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPoisonRig(t, 1, UploadWorkers, nil)
			twoChunkSessions(t, r, func(file agents.HistoryFile, seg int) error {
				if seg == 1 {
					return tc.change(file.Path)
				}
				return nil
			})
			sum := r.run()
			if len(sum.Failed) != 0 || sum.SkippedSessions[tc.skip] != 1 {
				t.Fatalf("failed=%+v skipped=%v, want s-01 skipped as %s", sum.Failed, sum.SkippedSessions, tc.skip)
			}
			if att, ok := attemptsOf(r.state(), "s-01"); !ok || att != 0 {
				t.Fatalf("in progress=%v attempts=%d, want s-01 left in progress without a strike", ok, att)
			}
		})
	}
}

func TestTranscriptChangedDuringTheLastFailedPostIsNotQuarantined(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	var path string
	r := newPoisonRig(t, 1, UploadWorkers, func(w http.ResponseWriter, _ string) {
		if posts.Add(1) == 6 {
			mod := poisonNow.Add(-47 * time.Hour)
			_ = os.Chtimes(path, mod, mod)
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	path = filepath.Join(t.TempDir(), "s-01.jsonl")
	old := poisonNow.Add(-48 * time.Hour)
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	r.src.files[0].Path = path
	r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, poisonNow.Add(-47*time.Hour)) })
	sum := r.run()
	if len(sum.Failed) != 0 || sum.SkippedSessions[SkipActive] != 1 {
		t.Fatalf("failed=%+v skipped=%v, want s-01 skipped as active", sum.Failed, sum.SkippedSessions)
	}
	assertStillAtTwoStrikes(t, r, 1)
}

func TestConcurrentServerFailuresStrikeAtMostOneSession(t *testing.T) {
	t.Parallel()
	healthyDone := make(chan struct{})
	var once sync.Once
	r := newPoisonRig(t, 10, UploadWorkers, func(w http.ResponseWriter, body string) {
		if strings.Contains(body, "PROMPT_s-01") {
			w.WriteHeader(http.StatusOK)
			return
		}
		select {
		case <-healthyDone:
		case <-time.After(10 * time.Second):
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	r.opts.Sources = []agents.HistorySource{&wrapReader{r.src}}
	r.opts.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressSessionDone && ev.SessionID == "s-01" {
			once.Do(func() { close(healthyDone) })
		}
	}
	sum := r.run()
	st := r.state()
	struck := 0
	for _, rec := range st.InProgress {
		if rec.Attempts > 0 {
			struck++
		}
	}
	if struck != 1 || len(st.Failed) != 0 || len(sum.Failed) != 0 {
		t.Fatalf("struck=%d failed=%v, want exactly one strike and nothing failed", struck, st.Failed)
	}
	if !st.IsDone(SessionKey("claude", "s-01")) || sum.SentSessions != 1 || sum.SentSessions+skippedTotal(sum) != 10 {
		t.Fatalf("done s-01=%v sent=%d skipped=%v, want every session counted once", st.IsDone(SessionKey("claude", "s-01")), sum.SentSessions, sum.SkippedSessions)
	}
}

func TestConcurrentThirdStrikesQuarantineOneSessionPerRun(t *testing.T) {
	t.Parallel()
	r := newPoisonRig(t, 8, UploadWorkers, statusFor(http.StatusInternalServerError))
	r.seed(func(st *RouteState) {
		for i := 1; i <= 8; i++ {
			seedStruck(st, fmt.Sprintf("s-%02d", i), maxInProgressFailures-1, poisonNow.Add(-47*time.Hour))
		}
	})
	for run := 1; run <= 2; run++ {
		sum := r.run()
		st := r.state()
		if len(newlyFailed(sum)) != 1 || len(st.Failed) != run || len(st.InProgress) != 8-run {
			t.Fatalf("run %d: newly failed %v, state failed=%d in progress=%d, want one more quarantined", run, newlyFailed(sum), len(st.Failed), len(st.InProgress))
		}
		for key, rec := range st.InProgress {
			if rec.Attempts != maxInProgressFailures-1 {
				t.Fatalf("run %d: %s attempts=%d, want %d", run, key, rec.Attempts, maxInProgressFailures-1)
			}
		}
		if total := sum.SentSessions + len(newlyFailed(sum)) + skippedTotal(sum); total != 8 {
			t.Fatalf("run %d: sent+failed+skipped = %d (%v), want 8", run, total, sum.SkippedSessions)
		}
	}
}

func TestLedgerStrikeGuardSavesAndRespectsCancel(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	at := poisonNow
	st := RouteState{Account: "acc1", Profile: "default", Enrollment: "enr-a", ProjectID: "p-a"}
	plan := func(id string) *routeSessionPlan {
		return &routeSessionPlan{key: SessionKey("claude", id), file: agents.HistoryFile{SourceSystem: "claude", SessionID: id}}
	}
	for _, id := range []string{"p1", "p2", "p3", "p4"} {
		st.MarkInProgress("claude", id, at, 1, 1, at)
	}
	rec := st.InProgress[plan("p3").key]
	rec.Attempts = maxInProgressFailures - 1
	st.InProgress[plan("p3").key] = rec
	rec = st.InProgress[plan("p4").key]
	rec.Attempts = -4
	st.InProgress[plan("p4").key] = rec
	sum := newSummary(false)
	b := &routeBucket{project: routing.Project{EnrollmentID: "enr-a", ProjectID: "p-a"}, label: "a"}
	l := newRouteLedger(Options{StateDir: stateDir}, &st, b, func(ProgressEvent) {}, map[string]string{}, &sum)
	onDisk := func() RouteState {
		got, _, err := LoadState(stateDir, "acc1", "default", "enr-a", "p-a")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	ctx := context.Background()
	if err := l.done(plan("h1"), 1, 9, 1, 1, nil, at); err != nil {
		t.Fatal(err)
	}
	stop, err := l.recordSendFailure(ctx, plan("p1"), errors.New("HTTP 500"), at)
	if err != nil || stop == nil || stop.settled || !strings.Contains(stop.reason, "failed run 1 of 3") || !b.struck {
		t.Fatalf("strike 1: stop=%+v err=%v struck=%v", stop, err, b.struck)
	}
	disk := onDisk()
	if !disk.IsDone(plan("h1").key) || disk.InProgress[plan("p1").key].Attempts != 1 {
		t.Fatalf("disk after strike: done h1=%v p1 attempts=%d, want the buffered done saved with the strike", disk.IsDone(plan("h1").key), disk.InProgress[plan("p1").key].Attempts)
	}
	if stop, err := l.recordSendFailure(ctx, plan("p2"), errors.New("HTTP 500"), at); err != nil || stop == nil || st.InProgress[plan("p2").key].Attempts != 0 {
		t.Fatalf("second strike in one run: stop=%+v err=%v attempts=%d, want a neutral stop", stop, err, st.InProgress[plan("p2").key].Attempts)
	}
	if err := l.done(plan("h2"), 2, 9, 1, 1, nil, at); err != nil || b.struck {
		t.Fatalf("done: err=%v struck=%v, want the guard cleared", err, b.struck)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := l.recordSendFailure(cancelled, plan("p3"), errors.New("HTTP 500"), at); !errors.Is(err, context.Canceled) || st.InProgress[plan("p3").key].Attempts != maxInProgressFailures-1 {
		t.Fatalf("cancelled strike: err=%v attempts=%d", err, st.InProgress[plan("p3").key].Attempts)
	}
	if _, err := l.failed(cancelled, plan("p3"), &PermanentError{Status: 400, Reason: "bad"}, at); !errors.Is(err, context.Canceled) || !st.IsInProgress(plan("p3").key) {
		t.Fatalf("cancelled failure: err=%v, want p3 left in progress", err)
	}
	if stop, err := l.recordSendFailure(ctx, plan("p3"), errors.New("HTTP 500"), at); err != nil || stop != nil || len(sum.Failed) != 1 || !b.struck || b.rejected != 0 {
		t.Fatalf("strike 3: stop=%+v err=%v failed=%+v struck=%v rejected=%d, want quarantine that keeps the route going", stop, err, sum.Failed, b.struck, b.rejected)
	}
	if disk := onDisk(); disk.Failed[plan("p3").key].Reason == "" {
		t.Fatal("quarantined session not saved as failed")
	}
	if err := l.done(plan("h3"), 3, 9, 1, 1, nil, at); err != nil {
		t.Fatal(err)
	}
	if _, err := l.recordSendFailure(ctx, plan("p4"), errors.New("HTTP 500"), at); err != nil || st.InProgress[plan("p4").key].Attempts != 1 {
		t.Fatalf("negative attempts: err=%v attempts=%d, want clamped to strike 1", err, st.InProgress[plan("p4").key].Attempts)
	}
}

func TestStateFileKeepsStrikesAndCutoffsCompatible(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	path, err := StatePath(stateDir, "acc1", "default", "enr-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"version":1,"account":"acc1","profile":"default","enrollment":"enr-a","project_id":"p-a",
"in_progress":{"claude:s-01":{"source_system":"claude","session_id":"s-01","updated_at":"2026-11-25T11:00:00Z","source_mod_time":"2026-11-24T00:00:00Z"},
"claude:s-03":{"source_system":"claude","session_id":"s-03","updated_at":"2026-11-25T11:00:00Z","attempts":-7}},
"failed":{"claude:s-02":{"source_system":"claude","session_id":"s-02","failed_at":"2026-11-25T11:00:00Z","reason":"HTTP 400"}}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _, err := LoadState(stateDir, "acc1", "default", "enr-a", "p-a")
	if err != nil {
		t.Fatal(err)
	}
	if att, ok := attemptsOf(st, "s-01"); !ok || att != 0 || !st.Failed[SessionKey("claude", "s-02")].SourceModTime.IsZero() {
		t.Fatalf("legacy state: attempts=%d ok=%v failed=%+v", att, ok, st.Failed)
	}
	st.MarkInProgress("claude", "s-03", poisonNow, 1, 1, poisonNow)
	if att, _ := attemptsOf(st, "s-03"); att != 0 {
		t.Fatalf("negative attempts resumed as %d, want 0", att)
	}
	st.MarkInProgress("claude", "s-02", poisonNow, 1, 1, poisonNow.Add(-time.Hour))
	if rec := st.InProgress[SessionKey("claude", "s-02")]; rec.Attempts != maxInProgressFailures-1 || !rec.SourceModTime.Equal(poisonNow.Add(-time.Hour)) {
		t.Fatalf("retried legacy failure: %+v, want attempts %d and the current cutoff", rec, maxInProgressFailures-1)
	}
	st.MarkDone("claude", "s-01", poisonNow, 1, 1)
	raw, err := json.Marshal(st.Done[SessionKey("claude", "s-01")])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "attempts") {
		t.Fatalf("done record %s carries attempts", raw)
	}
	raw, err = json.Marshal(st.InProgress[SessionKey("claude", "s-02")])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"attempts":2`) {
		t.Fatalf("in-progress record %s, want attempts saved", raw)
	}
}

func TestSetAsidePartlySentParentDoesNotHideItsChild(t *testing.T) {
	t.Parallel()
	for _, planFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("planFirst=%v", planFirst), func(t *testing.T) {
			t.Parallel()
			r := newPoisonRig(t, 3, UploadWorkers, func(w http.ResponseWriter, body string) {
				if strings.Contains(body, "PROMPT_s-01_PART2") {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusOK)
			})
			twoChunkSessions(t, r, nil)
			r.src.files[1].ParentSessionID = "s-01"
			r.src.files[2].ParentSessionID = "s-01"
			later := r.src.files[2]
			r.src.files = r.src.files[:2]
			holdings := stubHoldings{heldByProject: map[string]HeldSet{}}
			r.opts.Holdings = holdings
			r.opts.PlanFirst = planFirst
			r.run()
			held := NewHeldSet()
			held.Add("claude", "s-01")
			holdings.heldByProject["project-a"] = held
			for range maxInProgressFailures - 1 {
				r.run()
			}
			st := r.state()
			if _, failed := st.IsFailed(SessionKey("claude", "s-01")); !failed || !st.IsDone(SessionKey("claude", "s-02")) {
				t.Fatalf("run 3: parent failed=%v child done=%v, want the parent set aside and its child uploaded", failed, st.IsDone(SessionKey("claude", "s-02")))
			}
			r.src.files = append(r.src.files, later)
			r.run()
			if st = r.state(); !st.IsDone(SessionKey("claude", "s-03")) {
				t.Fatal("run 4: a child found after its parent was set aside was skipped as held")
			}
		})
	}
}
