package history

import (
	"context"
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
)

var poisonNow = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

type poisonReply func(w http.ResponseWriter, body string)

type poisonRig struct {
	t        *testing.T
	srv      *httptest.Server
	opts     Options
	stateDir string
	src      *stubHistorySource
	reply    atomic.Pointer[poisonReply]
	mu       sync.Mutex
	posts    map[string]int
}

func newPoisonRig(t *testing.T, sessions, workers int, reply poisonReply) *poisonRig {
	t.Helper()
	r := &poisonRig{t: t, posts: map[string]int{}}
	r.setReply(reply)
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		body := string(raw)
		r.mu.Lock()
		for _, id := range sessionIDsIn(body) {
			r.posts[id]++
		}
		r.mu.Unlock()
		(*r.reply.Load())(w, body)
	}))
	t.Cleanup(r.srv.Close)
	r.src = numberedSessions("", sessions, poisonNow)
	r.opts, r.stateDir = queueTestOpts(t, r.srv, workers, r.src)
	r.opts.Transport.InitialBackoff = time.Millisecond
	r.opts.Transport.MaxBackoff = time.Millisecond
	r.opts.Transport.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return r
}

func sessionIDsIn(body string) []string {
	var ids []string
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("s-%02d", i)
		if strings.Contains(body, "PROMPT_"+id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (r *poisonRig) setReply(reply poisonReply) {
	if reply == nil {
		reply = statusFor(http.StatusOK)
	}
	r.reply.Store(&reply)
}

func (r *poisonRig) postsFor(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.posts[id]
}

func statusFor(code int, only ...string) poisonReply {
	return func(w http.ResponseWriter, body string) {
		if len(only) > 0 && !containsAny(body, only) {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(code)
	}
}

func containsAny(body string, ids []string) bool {
	for _, id := range ids {
		if strings.Contains(body, "PROMPT_"+id) {
			return true
		}
	}
	return false
}

func (r *poisonRig) run() Summary {
	r.t.Helper()
	sum, err := Upload(context.Background(), r.opts)
	if err != nil {
		r.t.Fatalf("upload: %v", err)
	}
	return sum
}

func (r *poisonRig) state() RouteState {
	r.t.Helper()
	return loadQueueState(r.t, r.stateDir)
}

func (r *poisonRig) seed(edit func(st *RouteState)) {
	r.t.Helper()
	st := NewRouteState("acc1", "default", "enr-project-a", "project-a")
	edit(&st)
	if err := SaveState(r.stateDir, st); err != nil {
		r.t.Fatal(err)
	}
}

func seedStruck(st *RouteState, id string, attempts int, mod time.Time) {
	st.MarkInProgress("claude", id, poisonNow.Add(-time.Hour), 1, 10, mod)
	rec := st.InProgress[SessionKey("claude", id)]
	rec.Attempts = attempts
	st.InProgress[SessionKey("claude", id)] = rec
}

func attemptsOf(st RouteState, id string) (int, bool) {
	rec, ok := st.InProgress[SessionKey("claude", id)]
	return rec.Attempts, ok
}

func skippedTotal(sum Summary) int {
	n := 0
	for _, v := range sum.SkippedSessions {
		n += v
	}
	return n
}

func TestPoisonSessionIsSetAsideOnTheThirdRunAndHealthySessionsUpload(t *testing.T) {
	t.Parallel()
	for _, planFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("planFirst=%v", planFirst), func(t *testing.T) {
			t.Parallel()
			r := newPoisonRig(t, 3, UploadWorkers, statusFor(http.StatusInternalServerError, "s-01"))
			r.opts.PlanFirst = planFirst
			for run := 1; run <= 2; run++ {
				sum := r.run()
				att, inProgress := attemptsOf(r.state(), "s-01")
				if !inProgress || att != run || sum.SentSessions != 0 || sum.SkippedSessions[SkipSendFailed] != 3 {
					t.Fatalf("run %d: in progress=%v attempts=%d sent=%d skipped=%v, want s-01 at %d strikes and the project paused", run, inProgress, att, sum.SentSessions, sum.SkippedSessions, run)
				}
				if len(sum.ProjectIssues) != 1 || !strings.Contains(sum.ProjectIssues[0].Reason, fmt.Sprintf("failed run %d of 3", run)) {
					t.Fatalf("run %d: project issues %+v, want one naming failed run %d of 3", run, sum.ProjectIssues, run)
				}
			}
			var failedEvents atomic.Int32
			r.opts.Progress = func(ev ProgressEvent) {
				if ev.Kind == ProgressSessionFailed && ev.SessionID == "s-01" {
					failedEvents.Add(1)
				}
			}
			sum := r.run()
			if got := newlyFailed(sum); len(got) != 1 || got[0] != "s-01" || failedEvents.Load() != 1 {
				t.Fatalf("run 3: newly failed %v (%d events), want s-01 set aside once", got, failedEvents.Load())
			}
			if !strings.Contains(sum.Failed[0].Reason, "HTTP 500 after 6 attempts") {
				t.Errorf("run 3: failed reason %q, want the real server error", sum.Failed[0].Reason)
			}
			if sum.SentSessions != 2 || len(sum.ProjectIssues) != 0 {
				t.Fatalf("run 3: sent=%d issues=%+v, want s-02 and s-03 uploaded in the same run", sum.SentSessions, sum.ProjectIssues)
			}
			st := r.state()
			if len(st.InProgress) != 0 || len(st.Done) != 2 || len(st.Failed) != 1 {
				t.Fatalf("run 3 state: in progress=%d done=%d failed=%d, want 0/2/1", len(st.InProgress), len(st.Done), len(st.Failed))
			}
			sum = r.run()
			if len(newlyFailed(sum)) != 0 || sum.SentSessions != 0 || len(sum.ProjectIssues) != 0 || sum.SkippedSessions[SkipFailedPreviously] != 1 {
				t.Fatalf("run 4: newly failed %v sent=%d issues=%+v skipped=%v, want s-01 skipped as failed before", newlyFailed(sum), sum.SentSessions, sum.ProjectIssues, sum.SkippedSessions)
			}
			if got := r.postsFor("s-01"); got != 18 {
				t.Errorf("s-01 posts = %d, want 18 (6 per failed run)", got)
			}
		})
	}
}

func TestSuccessfulUploadLetsTheNextPoisonSessionTakeAStrike(t *testing.T) {
	t.Parallel()
	r := newPoisonRig(t, 3, UploadWorkers, statusFor(http.StatusInternalServerError, "s-01", "s-03"))
	r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, poisonNow.Add(-47*time.Hour)) })
	sum := r.run()
	if got := newlyFailed(sum); len(got) != 1 || got[0] != "s-01" || sum.SentSessions != 1 {
		t.Fatalf("newly failed %v sent=%d, want s-01 set aside and s-02 sent", got, sum.SentSessions)
	}
	if att, ok := attemptsOf(r.state(), "s-03"); !ok || att != 1 {
		t.Fatalf("s-03 in progress=%v attempts=%d, want strike 1 after s-02 succeeded", ok, att)
	}
	if len(sum.ProjectIssues) != 1 || !strings.Contains(sum.ProjectIssues[0].Reason, "failed run 1 of 3") {
		t.Fatalf("project issues %+v, want s-03 failed run 1 of 3", sum.ProjectIssues)
	}
}

func TestSustainedOutageSetsAsideOneSessionPerThreeFailedRuns(t *testing.T) {
	t.Parallel()
	r := newPoisonRig(t, 4, UploadWorkers, statusFor(http.StatusInternalServerError))
	want := []struct {
		failed   int
		struck   string
		attempts int
	}{{0, "s-01", 1}, {0, "s-01", 2}, {1, "s-02", 0}, {1, "s-02", 1}, {1, "s-02", 2}}
	for i, w := range want {
		sum := r.run()
		st := r.state()
		if len(st.Failed) != w.failed || sum.SentSessions != 0 {
			t.Fatalf("run %d: failed=%d sent=%d, want %d failed and nothing sent", i+1, len(st.Failed), sum.SentSessions, w.failed)
		}
		if att, ok := attemptsOf(st, w.struck); !ok || att != w.attempts {
			t.Fatalf("run %d: %s in progress=%v attempts=%d, want %d", i+1, w.struck, ok, att, w.attempts)
		}
		for _, id := range []string{"s-03", "s-04"} {
			if att, _ := attemptsOf(st, id); att != 0 {
				t.Fatalf("run %d: %s took %d strikes during the outage", i+1, id, att)
			}
		}
	}
	r.setReply(statusFor(http.StatusOK))
	if sum := r.run(); sum.SentSessions != 3 || len(sum.ProjectIssues) != 0 {
		t.Fatalf("run 6: sent=%d issues=%+v, want s-02..s-04 uploaded once the server recovers", sum.SentSessions, sum.ProjectIssues)
	}
	r.opts.RetryFailed = true
	if sum := r.run(); sum.SentSessions != 1 || len(sum.Failed) != 0 {
		t.Fatalf("retry: sent=%d failed=%+v, want s-01 recovered", sum.SentSessions, sum.Failed)
	}
	if st := r.state(); len(st.Done) != 4 || len(st.Failed) != 0 || len(st.InProgress) != 0 {
		t.Fatalf("final state done=%d failed=%d in progress=%d, want all 4 done", len(st.Done), len(st.Failed), len(st.InProgress))
	}
}

func TestTwoRunOutageRecoversWithoutRetryFailed(t *testing.T) {
	t.Parallel()
	r := newPoisonRig(t, 1, UploadWorkers, statusFor(http.StatusBadGateway))
	for run := 1; run <= 2; run++ {
		r.run()
		if att, ok := attemptsOf(r.state(), "s-01"); !ok || att != run {
			t.Fatalf("run %d: in progress=%v attempts=%d, want %d", run, ok, att, run)
		}
	}
	r.setReply(statusFor(http.StatusOK))
	sum := r.run()
	st := r.state()
	if sum.SentSessions != 1 || len(st.Failed) != 0 || !st.IsDone(SessionKey("claude", "s-01")) {
		t.Fatalf("run 3: sent=%d failed=%v, want s-01 done", sum.SentSessions, st.Failed)
	}
	if st.Done[SessionKey("claude", "s-01")].Attempts != 0 {
		t.Fatal("done record kept a strike count")
	}
}

func TestRetryFailedPoisonSessionReturnsToFailedInOneRunAndHealthySessionsUpload(t *testing.T) {
	t.Parallel()
	r := newPoisonRig(t, 2, UploadWorkers, statusFor(http.StatusInternalServerError, "s-01"))
	r.seed(func(st *RouteState) {
		st.MarkFailed("claude", "s-01", poisonNow.Add(-time.Hour), "ingest returned HTTP 500 after 6 attempts", 0)
	})
	r.opts.RetryFailed = true
	sum := r.run()
	if got := newlyFailed(sum); len(got) != 1 || got[0] != "s-01" || sum.SentSessions != 1 || len(sum.ProjectIssues) != 0 {
		t.Fatalf("newly failed %v sent=%d issues=%+v, want s-01 back in failed and s-02 sent in one run", got, sum.SentSessions, sum.ProjectIssues)
	}
	if got := r.postsFor("s-01"); got != 6 {
		t.Errorf("s-01 posts = %d, want one failed run of 6", got)
	}
}

type cutoffSource struct {
	*stubHistorySource
	mu   sync.Mutex
	maxs []time.Time
}

func (s *cutoffSource) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	s.mu.Lock()
	s.maxs = append(s.maxs, opts.MaxRecordTime)
	s.mu.Unlock()
	return s.stubHistorySource.ReadHistory(ctx, file, opts, emit)
}

func TestQuarantineKeepsTheFirstAttemptCutoffForRetryFailed(t *testing.T) {
	t.Parallel()
	cutoff := poisonNow.Add(-49 * time.Hour)
	r := newPoisonRig(t, 1, UploadWorkers, statusFor(http.StatusInternalServerError))
	r.src.files[0].ModTime = poisonNow.Add(-47 * time.Hour)
	cwd := r.src.segments["s-01"][0].Cwd
	r.src.segments["s-01"] = []agents.HistorySegment{
		makeNativeSegment("claude", "s-01", cwd, "PROMPT_s-01_OLD", poisonNow.Add(-50*time.Hour)),
		makeNativeSegment("claude", "s-01", cwd, "PROMPT_s-01_NEW", poisonNow.Add(-48*time.Hour)),
	}
	src := &cutoffSource{stubHistorySource: r.src}
	r.opts.Sources = []agents.HistorySource{src}
	r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, cutoff) })
	if got := newlyFailed(r.run()); len(got) != 1 {
		t.Fatalf("newly failed %v, want s-01 set aside", got)
	}
	if rec := r.state().Failed[SessionKey("claude", "s-01")]; !rec.SourceModTime.Equal(cutoff) {
		t.Fatalf("failed record cutoff %v, want %v", rec.SourceModTime, cutoff)
	}
	r.opts.RetryFailed = true
	r.opts.DryRun = true
	if sum := r.run(); len(sum.Planned) != 1 || sum.Planned[0].Records != 1 {
		t.Fatalf("dry run planned %+v, want only the record before the cutoff", sum.Planned)
	}
	r.opts.DryRun = false
	r.setReply(func(w http.ResponseWriter, body string) {
		if strings.Contains(body, "PROMPT_s-01_NEW") {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	if sum := r.run(); sum.SentSessions != 1 {
		t.Fatalf("retry sent=%d failed=%+v, want s-01 sent without the turn after the cutoff", sum.SentSessions, sum.Failed)
	}
	src.mu.Lock()
	last := src.maxs[len(src.maxs)-1]
	src.mu.Unlock()
	if !last.Equal(cutoff) {
		t.Fatalf("retry read capped at %v, want the first attempt's %v", last, cutoff)
	}
}

func TestFailedToFailedKeepsTheFirstAttemptCutoff(t *testing.T) {
	t.Parallel()
	cutoff := poisonNow.Add(-49 * time.Hour)
	st := NewRouteState("acc1", "default", "enr-project-a", "project-a")
	seedStruck(&st, "s-01", 2, cutoff)
	st.MarkFailed("claude", "s-01", poisonNow, "HTTP 500", 0)
	st.MarkFailed("claude", "s-01", poisonNow.Add(time.Hour), "record too large", 0)
	if got := st.Failed[SessionKey("claude", "s-01")].SourceModTime; !got.Equal(cutoff) {
		t.Fatalf("failed -> failed cutoff %v, want %v", got, cutoff)
	}
	st.MarkInProgress("claude", "s-01", poisonNow.Add(2*time.Hour), 1, 10, poisonNow)
	rec := st.InProgress[SessionKey("claude", "s-01")]
	if !rec.SourceModTime.Equal(cutoff) || rec.Attempts != maxInProgressFailures-1 {
		t.Fatalf("retried record cutoff=%v attempts=%d, want %v and %d", rec.SourceModTime, rec.Attempts, cutoff, maxInProgressFailures-1)
	}
	st.MarkFailed("claude", "s-02", poisonNow, "HTTP 400", 0)
	st.MarkInProgress("claude", "s-02", poisonNow, 1, 10, poisonNow.Add(-time.Hour))
	if got := st.InProgress[SessionKey("claude", "s-02")].SourceModTime; !got.Equal(poisonNow.Add(-time.Hour)) {
		t.Fatalf("zero failed cutoff fell back to %v, want the current mod time", got)
	}
}
