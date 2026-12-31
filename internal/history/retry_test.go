package history

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func rejectingServer(t *testing.T, accept string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if accept != "" && strings.Contains(string(body), accept) {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"INVALID","message":"bad schema"}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func numberedSessions(repo string, n int, now time.Time) *stubHistorySource {
	src := &stubHistorySource{source: "claude", segments: map[string][]agents.HistorySegment{}}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("s-%02d", i)
		at := now.Add(-48*time.Hour - time.Duration(i)*time.Minute)
		src.files = append(src.files, agents.HistoryFile{SourceSystem: "claude", SessionID: id, ModTime: at})
		src.segments[id] = []agents.HistorySegment{makeNativeSegment("claude", id, repo, "PROMPT_"+id, at)}
	}
	return src
}

func newlyFailed(sum Summary) []string {
	var ids []string
	for _, f := range sum.Failed {
		if !f.Previously {
			ids = append(ids, f.SessionID)
		}
	}
	return ids
}

func TestRouteStopsAfterConsecutiveRejections(t *testing.T) {
	t.Parallel()
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	srv := rejectingServer(t, "")
	opts := uploadOpts(stateDir, singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, numberedSessions(repoA, 8, now))
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := newlyFailed(sum); len(got) != maxConsecutiveRejections {
		t.Errorf("failed sessions = %v, want %d", got, maxConsecutiveRejections)
	}
	if len(sum.ProjectIssues) != 1 || !strings.Contains(sum.ProjectIssues[0].Reason, "--retry-failed") || !strings.Contains(sum.ProjectIssues[0].Reason, "5 sessions in a row") || sum.ProjectIssues[0].Skipped != 3 {
		t.Errorf("project issues = %+v, want one naming 5 rejections and --retry-failed, 3 skipped", sum.ProjectIssues)
	}
	st, _, err := LoadState(stateDir, "acc1", "default", "enr-project-a", "project-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Failed) != maxConsecutiveRejections {
		t.Errorf("state holds %d failed sessions, want %d", len(st.Failed), maxConsecutiveRejections)
	}
}

func TestAcceptedSessionResetsRejectionCount(t *testing.T) {
	t.Parallel()
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	srv := rejectingServer(t, "PROMPT_s-03")
	opts := uploadOpts(t.TempDir(), singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, numberedSessions(repoA, 9, now))
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := newlyFailed(sum); len(got) != 7 || sum.SentSessions != 1 {
		t.Errorf("failed %v, sent %d; want 7 failed and 1 sent", got, sum.SentSessions)
	}
	if len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].Skipped != 1 {
		t.Errorf("project issues = %+v, want one with s-09 skipped", sum.ProjectIssues)
	}
}

func TestRetryFailedSendsPreviouslyFailedSession(t *testing.T) {
	t.Parallel()
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	srv, got := captureServer(t)
	st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	rs, _, err := LoadState(stateDir, "acc1", "default", "enr-project-a", "project-a")
	if err != nil {
		t.Fatal(err)
	}
	rs.MarkFailed("claude", "s-01", now.Add(-time.Hour), "HTTP 400: bad schema", 0)
	if err := SaveState(stateDir, rs); err != nil {
		t.Fatal(err)
	}
	run := func(retry, dryRun bool) Summary {
		t.Helper()
		opts := uploadOpts(stateDir, st, srv, now, numberedSessions(repoA, 1, now))
		opts.RetryFailed, opts.DryRun = retry, dryRun
		sum, err := Upload(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	if sum := run(false, true); len(sum.Planned) != 0 {
		t.Errorf("dry run without --retry-failed planned %+v", sum.Planned)
	}
	if sum := run(true, true); len(sum.Planned) != 1 || sum.Planned[0].Sessions != 1 || sum.Planned[0].EstimatedBytes == 0 {
		t.Errorf("dry run with --retry-failed planned %+v, want the failed session", sum.Planned)
	}
	if sum := run(false, false); sum.SentSessions != 0 || sum.SkippedSessions[SkipFailedPreviously] != 1 {
		t.Errorf("without --retry-failed: sent %d, skipped %v", sum.SentSessions, sum.SkippedSessions)
	}
	if sum := run(true, false); sum.SentSessions != 1 || len(sum.Failed) != 0 {
		t.Errorf("with --retry-failed: sent %d, failed %+v; want 1 sent", sum.SentSessions, sum.Failed)
	}
	if !strings.Contains(got()["project-a"], "PROMPT_s-01") {
		t.Errorf("the retried session was not uploaded")
	}
	rs, _, err = LoadState(stateDir, "acc1", "default", "enr-project-a", "project-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, failed := rs.IsFailed(SessionKey("claude", "s-01")); failed || !rs.IsDone(SessionKey("claude", "s-01")) {
		t.Errorf("state after retry: failed=%v done=%v, want done only", failed, rs.IsDone(SessionKey("claude", "s-01")))
	}
}

func TestQueuedRetryIncludesOnlyFailuresBeforeEnqueue(t *testing.T) {
	t.Parallel()
	now := time.Now()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	src := numberedSessions(repo, 2, now)
	opts := uploadOpts(t.TempDir(), st, rejectingServer(t, ""), now, src)
	rs := NewRouteState(opts.Account, opts.Profile, "enr-project-a", "project-a")
	rs.MarkFailed("claude", "s-01", now.Add(-time.Hour), "old", 0)
	rs.MarkFailed("claude", "s-02", now, "same instant", 0)
	if err := SaveState(opts.StateDir, rs); err != nil {
		t.Fatal(err)
	}
	opts.RetryFailed, opts.JobQueuedAt = true, now
	opts.Supervised, opts.JobGeneration = true, 1
	for pass := range 2 {
		sum, err := Upload(t.Context(), opts)
		if err != nil || len(newlyFailed(sum)) != 1-pass || sum.SkippedSessions[SkipFailedPreviously] != 1+pass {
			t.Fatalf("pass %d failures=%+v skips=%v err=%v", pass, sum.Failed, sum.SkippedSessions, err)
		}
	}
	for i := range src.files {
		src.files[i].OutsideSince = true
	}
	opts.DryRun = true
	if sum, err := Upload(t.Context(), opts); err != nil || len(sum.Planned) != 0 {
		t.Fatalf("new failures reopened outside the cutoff: plan=%v err=%v", sum.Planned, err)
	}
	opts.JobQueuedAt = now.Add(time.Minute)
	if sum, err := Upload(t.Context(), opts); err != nil || len(sum.Planned) != 1 || sum.Planned[0].Sessions != 2 {
		t.Fatalf("a new retry request did not include both failures: plan=%v err=%v", sum.Planned, err)
	}
}

func TestRejectionsAddUpOverTheRetriesOfARefusedUpload(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	start := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		since   time.Time
		answers string
		passes  int
		want    int
	}{
		"rejected":                 {start, "xxxx-", 4, 5},
		"one accepted between":     {start, "xxxx.xxx-", 2, 9},
		"not a retry":              {time.Time{}, "xxxx-", 2, 9},
		"rejected by an older job": {start.Add(30 * time.Minute), "xxxx-", 2, 9},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := int(posts.Add(1))
				switch (tc.answers + strings.Repeat("x", n))[n-1] {
				case 'x':
					w.WriteHeader(http.StatusBadRequest)
				case '-':
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			t.Cleanup(srv.Close)
			stateDir, now := t.TempDir(), start
			failed := 0
			for range tc.passes {
				opts := uploadOpts(stateDir, singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, numberedSessions(repo, 20, start))
				opts.Supervised, opts.CountFailedSince = true, tc.since
				opts.Now = func() time.Time { now = now.Add(time.Second); return now }
				sum, err := Upload(t.Context(), opts)
				if err != nil {
					t.Fatal(err)
				}
				failed += len(newlyFailed(sum))
				now = now.Add(time.Hour)
			}
			if failed != tc.want {
				t.Errorf("%d sessions failed over %d passes, want %d", failed, tc.passes, tc.want)
			}
		})
	}
}

func TestOnlyServerRejectionsCountOverRetries(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	st := NewRouteState("acc1", "default", "enr", "p")
	st.MarkFailed("claude", "bad", at, "HTTP 400 Bad Request", 0)
	st.MarkFailed("claude", "partly", at, "gateway rejected 1 record(s)", 1)
	st.MarkFailed("claude", "unreadable", at, "read transcript: unexpected EOF", 0)
	st.MarkFailed("claude", "outage", at, "HTTP 503 Service Unavailable", 0)
	if n := st.failedInARow(at); n != 2 {
		t.Errorf("%d failures counted, want the two the server rejected", n)
	}
}
