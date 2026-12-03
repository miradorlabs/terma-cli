package history

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type flightServer struct {
	srv      *httptest.Server
	inFlight atomic.Int32
	peak     atomic.Int32
	mu       sync.Mutex
	bodies   []string
}

func newFlightServer(t *testing.T, hold time.Duration, status func(body string) int) *flightServer {
	t.Helper()
	fs := &flightServer{}
	fs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := fs.inFlight.Add(1)
		defer fs.inFlight.Add(-1)
		for {
			prev := fs.peak.Load()
			if cur <= prev || fs.peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		body, _ := io.ReadAll(r.Body)
		time.Sleep(hold)
		fs.mu.Lock()
		fs.bodies = append(fs.bodies, string(body))
		fs.mu.Unlock()
		code := http.StatusOK
		if status != nil {
			code = status(string(body))
		}
		w.WriteHeader(code)
		if code == http.StatusBadRequest {
			_, _ = w.Write([]byte(`{"error":{"code":"INVALID","message":"bad schema"}}`))
		}
	}))
	t.Cleanup(fs.srv.Close)
	return fs
}

func queueTestOpts(t *testing.T, srv *httptest.Server, workers int, src agents.HistorySource) (Options, string) {
	t.Helper()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if stub, ok := src.(*stubHistorySource); ok {
		for id, segs := range stub.segments {
			for i := range segs {
				stub.segments[id][i].Cwd = repo
			}
		}
	}
	stateDir := t.TempDir()
	opts := uploadOpts(stateDir, singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, src)
	opts.Workers = workers
	return opts, stateDir
}

func loadQueueState(t *testing.T, stateDir string) RouteState {
	t.Helper()
	st, _, err := LoadState(stateDir, "acc1", "default", "enr-project-a", "project-a")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestUploadRunsUpToFourSessionsAtOnceAndKeepsEveryOutcome(t *testing.T) {
	t.Parallel()
	fs := newFlightServer(t, 40*time.Millisecond, nil)
	opts, stateDir := queueTestOpts(t, fs.srv, UploadWorkers, numberedSessions("", 12, time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)))
	var mu sync.Mutex
	var done []int
	opts.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressSessionDone {
			mu.Lock()
			done = append(done, ev.Index)
			mu.Unlock()
		}
	}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if sum.SentSessions != 12 || len(done) != 12 || sum.Interrupted {
		t.Fatalf("sent=%d done events=%d interrupted=%v, want all 12 sent", sum.SentSessions, len(done), sum.Interrupted)
	}
	if peak := fs.peak.Load(); peak < 2 || peak > UploadWorkers {
		t.Fatalf("peak in-flight = %d, want 2..%d", peak, UploadWorkers)
	}
	st := loadQueueState(t, stateDir)
	if len(st.Done) != 12 || len(st.InProgress) != 0 {
		t.Fatalf("state done=%d in_progress=%d, want 12 done and none in progress", len(st.Done), len(st.InProgress))
	}
}

func TestUploadStaysSerialBelowEightSessionsOrWithoutWorkers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		sessions int
		workers  int
	}{{"seven sessions", 7, UploadWorkers}, {"no workers", 12, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := newFlightServer(t, 10*time.Millisecond, nil)
			opts, _ := queueTestOpts(t, fs.srv, tc.workers, numberedSessions("", tc.sessions, time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)))
			sum, err := Upload(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if sum.SentSessions != tc.sessions || fs.peak.Load() != 1 {
				t.Fatalf("sent=%d peak=%d, want %d sent one at a time", sum.SentSessions, fs.peak.Load(), tc.sessions)
			}
		})
	}
}

func TestConcurrentRouteStopCountsEveryUnfinishedSessionOnce(t *testing.T) {
	t.Parallel()
	fs := newFlightServer(t, 20*time.Millisecond, func(body string) int {
		if strings.Contains(body, "PROMPT_s-01") || strings.Contains(body, "PROMPT_s-02") {
			return http.StatusOK
		}
		return http.StatusForbidden
	})
	opts, stateDir := queueTestOpts(t, fs.srv, UploadWorkers, numberedSessions("", 12, time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)))
	var blocked atomic.Int32
	opts.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressRouteBlocked {
			blocked.Add(1)
		}
	}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatalf("err = %v, want the route stopped without a fatal error", err)
	}
	if sum.Interrupted {
		t.Fatal("a route stop must not read as interrupted")
	}
	if len(sum.ProjectIssues) != 1 || blocked.Load() != 1 {
		t.Fatalf("issues=%+v blocked events=%d, want exactly one", sum.ProjectIssues, blocked.Load())
	}
	issue := sum.ProjectIssues[0]
	if sum.SentSessions+issue.Skipped != 12 || sum.SkippedSessions[SkipSendFailed] != issue.Skipped {
		t.Fatalf("sent=%d skipped=%d (%v), want every session sent or counted skipped once", sum.SentSessions, issue.Skipped, sum.SkippedSessions)
	}
	st := loadQueueState(t, stateDir)
	if len(st.Done) != sum.SentSessions {
		t.Fatalf("state done=%d, sent=%d: every sent session must be saved", len(st.Done), sum.SentSessions)
	}
}

func TestConcurrentFatalErrorWinsOverCancelledWorkers(t *testing.T) {
	t.Parallel()
	fs := newFlightServer(t, 20*time.Millisecond, nil)
	opts, stateDir := queueTestOpts(t, fs.srv, UploadWorkers, numberedSessions("", 12, time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)))
	st := opts.State
	var calls atomic.Int32
	opts.ReloadState = func() (routing.State, error) {
		if calls.Add(1) > 10 {
			return routing.State{}, &AccountChangedError{Err: errors.New("signed in as someone else")}
		}
		return st, nil
	}
	sum, err := Upload(context.Background(), opts)
	if _, ok := errors.AsType[*AccountChangedError](err); !ok {
		t.Fatalf("err = %T %v, want *AccountChangedError, not a cancelled worker's error", err, err)
	}
	if sum.Interrupted {
		t.Fatal("an account change is not an interruption")
	}
	if got := len(loadQueueState(t, stateDir).Done); got != sum.SentSessions {
		t.Fatalf("state done=%d, sent=%d: done sessions must be saved before a fatal error returns", got, sum.SentSessions)
	}
}

func TestConcurrentCancelSavesFinishedSessionsAndReadsAsInterrupted(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var sent atomic.Int32
	fs := newFlightServer(t, 20*time.Millisecond, func(string) int {
		if sent.Add(1) == 6 {
			cancel()
		}
		return http.StatusOK
	})
	opts, stateDir := queueTestOpts(t, fs.srv, UploadWorkers, numberedSessions("", 20, time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)))
	sum, err := Upload(ctx, opts)
	if !errors.Is(err, context.Canceled) || !sum.Interrupted {
		t.Fatalf("err=%v interrupted=%v, want context.Canceled and interrupted", err, sum.Interrupted)
	}
	if sum.SentSessions == 0 || sum.SentSessions >= 20 {
		t.Fatalf("sent = %d, want some but not all sessions", sum.SentSessions)
	}
	if got := len(loadQueueState(t, stateDir).Done); got != sum.SentSessions {
		t.Fatalf("state done=%d, sent=%d: cancel must flush finished sessions", got, sum.SentSessions)
	}
}

type parentOrderSource struct {
	*stubHistorySource
	mu      sync.Mutex
	present map[string]bool
}

func (p *parentOrderSource) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if file.ParentSessionID != "" && opts.ParentPresent != nil {
		p.mu.Lock()
		p.present[file.SessionID] = opts.ParentPresent(file.ParentSessionID)
		p.mu.Unlock()
	}
	return p.stubHistorySource.ReadHistory(ctx, file, opts, emit)
}

func TestConcurrentChildWaitsForItsParentToFinish(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stub := numberedSessions("", 12, now)
	for i := range stub.files {
		if i%2 == 1 {
			stub.files[i].ParentSessionID = stub.files[i-1].SessionID
		}
	}
	src := &parentOrderSource{stubHistorySource: stub, present: map[string]bool{}}
	fs := newFlightServer(t, 30*time.Millisecond, nil)
	opts, _ := queueTestOpts(t, fs.srv, UploadWorkers, stub)
	opts.Sources = []agents.HistorySource{src}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if sum.SentSessions != 12 {
		t.Fatalf("sent = %d, want 12", sum.SentSessions)
	}
	for i := 1; i < 12; i += 2 {
		id := fmt.Sprintf("s-%02d", i+1)
		if !src.present[id] {
			t.Errorf("child %s read before its parent finished: %v", id, src.present)
		}
	}
}

func TestLedgerSavesDoneSessionsInBatchesAndFlushes(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	st := RouteState{Account: "acc1", Profile: "default", Enrollment: "enr-a", ProjectID: "p-a"}
	sum := newSummary(false)
	b := &routeBucket{project: routing.Project{EnrollmentID: "enr-a", ProjectID: "p-a"}, label: "a"}
	l := newRouteLedger(Options{StateDir: stateDir}, &st, b, func(ProgressEvent) {}, map[string]string{}, &sum)
	onDisk := func() int {
		got, _, err := LoadState(stateDir, "acc1", "default", "enr-a", "p-a")
		if err != nil {
			t.Fatal(err)
		}
		return len(got.Done)
	}
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for i := range doneSaveBatch - 1 {
		sp := &routeSessionPlan{key: SessionKey("claude", fmt.Sprint(i)), file: agents.HistoryFile{SourceSystem: "claude", SessionID: fmt.Sprint(i)}}
		if err := l.done(sp, i+1, 40, 1, 1, nil, at); err != nil {
			t.Fatal(err)
		}
	}
	if n := onDisk(); n != 0 {
		t.Fatalf("%d done sessions on disk after %d, want none before the batch fills", n, doneSaveBatch-1)
	}
	sp := &routeSessionPlan{key: SessionKey("claude", "last"), file: agents.HistoryFile{SourceSystem: "claude", SessionID: "last"}}
	if err := l.done(sp, doneSaveBatch, 40, 1, 1, nil, at); err != nil {
		t.Fatal(err)
	}
	if n := onDisk(); n != doneSaveBatch {
		t.Fatalf("%d done sessions on disk, want %d once the batch fills", n, doneSaveBatch)
	}
	extra := &routeSessionPlan{key: SessionKey("claude", "extra"), file: agents.HistoryFile{SourceSystem: "claude", SessionID: "extra"}}
	if err := l.done(extra, doneSaveBatch+1, 40, 1, 1, nil, at); err != nil {
		t.Fatal(err)
	}
	if err := l.flush(); err != nil {
		t.Fatal(err)
	}
	if n := onDisk(); n != doneSaveBatch+1 {
		t.Fatalf("%d done sessions on disk after flush, want %d", n, doneSaveBatch+1)
	}
	next := &routeSessionPlan{key: SessionKey("claude", "next"), file: agents.HistoryFile{SourceSystem: "claude", SessionID: "next"}}
	if err := l.markInProgress(next, at, at); err != nil {
		t.Fatal(err)
	}
	got, _, _ := LoadState(stateDir, "acc1", "default", "enr-a", "p-a")
	if !got.IsInProgress(next.key) {
		t.Fatal("a session must be saved in progress before its first byte is sent")
	}
}

type cancelOnReadSource struct {
	*stubHistorySource
	cancel context.CancelFunc
}

func (s *cancelOnReadSource) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if opts.IncludeSupplemental {
		s.cancel()
	}
	return s.stubHistorySource.ReadHistory(ctx, file, opts, emit)
}

func TestCtrlCDuringAResumedSessionsLookupKeepsItsResumeMark(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stub := numberedSessions("", 1, now)
	fs := newFlightServer(t, 0, nil)
	opts, stateDir := queueTestOpts(t, fs.srv, UploadWorkers, stub)
	opts.Sources = []agents.HistorySource{&cancelOnReadSource{stubHistorySource: stub, cancel: cancel}}
	st := RouteState{Account: "acc1", Profile: "default", Enrollment: "enr-project-a", ProjectID: "project-a"}
	st.MarkInProgress("claude", "s-01", now.Add(-time.Hour), 1, 10, now.Add(-48*time.Hour))
	if err := SaveState(stateDir, st); err != nil {
		t.Fatal(err)
	}
	_, _ = Upload(ctx, opts)
	if got := loadQueueState(t, stateDir); !got.IsInProgress(SessionKey("claude", "s-01")) {
		t.Fatalf("in progress = %v: a Ctrl-C during the lookup must keep the resume mark, or holdings later skips the partly sent session as held", got.InProgress)
	}
}
