package history

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestHoldingsFallbackChecksEveryProject(t *testing.T) {
	testHoldingsFallbackChecksEveryProject(t, false)
}

func TestReviewHoldingsFallbackChecksEveryProject(t *testing.T) {
	testHoldingsFallbackChecksEveryProject(t, true)
}

func testHoldingsFallbackChecksEveryProject(t *testing.T, review bool) {
	for _, change := range []bool{false, true} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method == http.MethodPost {
				w.WriteHeader(404)
				return
			}
			_, _ = w.Write([]byte(`{"project_id":"project-a","sessions":[],"pagination":{"page":1,"per_page":200,"total":0,"total_pages":1}}`))
		}))
		defer server.Close()
		repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
		now := time.Now()
		state := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
		var otlp *httptest.Server
		if review {
			state.Profile = "default"
			otlp = httptest.NewServer(new(reviewCapture))
			defer otlp.Close()
		} else {
			otlp, _ = orderServer(t)
		}
		src := numberedSessions(repo, 1, now)
		src.files[0].ParentSessionID = "parent"
		opts := uploadOpts(t.TempDir(), state, otlp, now, src)
		if review {
			opts.ReviewUploads = true
			opts.UserIDFor = func(routing.Project, string) string { return "person" }
		}
		opts.Holdings = batchChecker(server)
		opts.ReloadState = func() (routing.State, error) {
			fresh := state
			if change && calls.Load() > 0 {
				fresh.ConsentGeneration++
			}
			return fresh, nil
		}
		sum, err := Upload(t.Context(), opts)
		if err != nil || change && (calls.Load() != 1 || sum.SentSessions != 0 || sum.SkippedSessions[SkipPolicyChanged] != 1 || len(sum.ProjectIssues) != 1 || !sum.ProjectIssues[0].Retryable) || !change && (calls.Load() != 2 || sum.SentSessions != 1) {
			t.Errorf("changed=%v requests=%d sent=%d skips=%v err=%v", change, calls.Load(), sum.SentSessions, sum.SkippedSessions, err)
		}
	}
}

func TestRecoveredWorktreeRechecksBindingBeforeEachAttempt(t *testing.T) {
	testRecoveredWorktreeRechecksBindingBeforeEachAttempt(t, false)
}

func TestReviewRecoveredWorktreeRechecksBindingBeforeEachAttempt(t *testing.T) {
	testRecoveredWorktreeRechecksBindingBeforeEachAttempt(t, true)
}

func testRecoveredWorktreeRechecksBindingBeforeEachAttempt(t *testing.T, review bool) {
	for _, phase := range []string{"ancestor", "fallback", "ingest", "positive"} {
		t.Run(phase, func(t *testing.T) {
			db, cwd, _ := missingWorktree(t)
			var calls atomic.Int32
			invalidate := func() {
				if _, err := db.Exec("UPDATE projection_projects SET deleted_at='removed'"); err != nil {
					t.Error(err)
				}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if review && r.URL.Path == endPath {
					w.Header().Set(reviewHeader, "1")
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if calls.Add(1) == 1 {
					invalidate()
					if phase == "fallback" {
						w.WriteHeader(404)
						return
					}
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(429)
				}
			}))
			defer srv.Close()
			now := time.Now()
			path := filepath.Join(t.TempDir(), "rollout")
			writeOldFile(t, path, now)
			src := sessionsSource("claude", cwd, now, agents.HistoryFile{SessionID: "s-0", Path: path, ModTime: now.Add(-3 * time.Hour)})
			opts := uploadOpts(t.TempDir(), twoOrgState(now, true), srv, now, src)
			if review {
				opts.ReviewUploads = true
				opts.State.Profile = "default"
				opts.UserIDFor = func(routing.Project, string) string { return "person" }
			}
			seedWorktreeCache(t, opts, cachedSegment{Cwd: cwd, FallbackRepoURL: "https://github.com/org-a/app", RecordCount: 1})
			opts.Transport.Sleep = func(context.Context, time.Duration) error { return nil }
			want := int32(1)
			switch phase {
			case "ancestor":
				want = 0
				src.files[0].ParentSessionID = "parent"
				opts.Holdings = holdingsFunc(func(ctx context.Context, p routing.Project, ids []string) (HeldSet, error) {
					invalidate()
					return batchChecker(srv).Check(ctx, p, []string{"parent"})
				})
			case "fallback":
				opts.Holdings = batchChecker(srv)
			case "positive":
				want = 2
				opts.Transport.Sleep = func(context.Context, time.Duration) error {
					_, err := db.Exec("UPDATE projection_projects SET deleted_at=NULL")
					return err
				}
			}
			sum, err := Upload(t.Context(), opts)
			if err != nil || calls.Load() != want || sum.SentSessions != int(want/2) {
				t.Fatalf("requests=%d want=%d sent=%d err=%v", calls.Load(), want, sum.SentSessions, err)
			}
		})
	}
}

func TestHoldingsWaitBudgets(t *testing.T) {
	for _, budget := range []time.Duration{time.Second, 10 * time.Minute} {
		o := newOfflineTracker(budget, true, false, func() float64 { return 1 })
		for {
			if _, ok := o.next(); !ok {
				break
			}
		}
		if o.elapsed != budget {
			t.Errorf("wait=%v budget=%v", o.elapsed, budget)
		}
	}
	for _, status := range []int{429, 503} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(status)
		}))
		defer srv.Close()
		c := batchChecker(srv)
		c.InfiniteThrottle = true
		var slept time.Duration
		c.Sleep = func(_ context.Context, d time.Duration) error { slept = d; return context.Canceled }
		_, err := c.Check(t.Context(), routing.Project{ProjectID: "project-a"}, []string{"s"})
		if !errors.Is(err, context.Canceled) || slept != time.Hour {
			t.Errorf("HTTP %d wait=%v err=%v", status, slept, err)
		}
		c.InfiniteThrottle = false
		slept = 0
		_, err = c.Check(t.Context(), routing.Project{ProjectID: "project-a"}, []string{"s"})
		if !errors.Is(err, context.Canceled) || slept != time.Minute {
			t.Errorf("ordinary HTTP %d wait=%v err=%v", status, slept, err)
		}
	}
	if d, _ := newThrottleTrackerFor(func() float64 { return 0 }, true).next(time.Hour); d != time.Hour {
		t.Errorf("ingest wait=%v", d)
	}
}

func TestRequiredCheckoutIsRecheckedBeforeLookupAndUploadRetries(t *testing.T) {
	for _, phase := range []string{"fallback", "ingest", "origin-change", "unchanged"} {
		t.Run(phase, func(t *testing.T) {
			repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
			now := time.Now()
			src := numberedSessions(repo, 1, now)
			id := src.files[0].SessionID
			src.segments[id][0].RequiresCheckout = true
			src.segments[id][0].FallbackRepoURL = "https://github.com/org-a/repo-a"
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) > 1 {
					return
				}
				switch phase {
				case "unchanged":
				case "origin-change":
					if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[remote \"origin\"]\nurl = https://github.com/org-a/other.git\n"), 0600); err != nil {
						t.Error(err)
					}
				default:
					if err := os.Rename(repo, repo+"-moved"); err != nil {
						t.Error(err)
					}
				}
				if phase == "fallback" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer server.Close()
			st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
			opts := uploadOpts(t.TempDir(), st, server, now, src)
			opts.Transport.Sleep = func(context.Context, time.Duration) error { return nil }
			want := int32(1)
			if phase == "fallback" {
				opts.Holdings = batchChecker(server)
			}
			if phase == "unchanged" {
				want = 2
			}
			sum, err := Upload(t.Context(), opts)
			if err != nil || attempts.Load() != want || sum.SentSessions != int(want-1) {
				t.Fatalf("requests=%d want %d, sent=%d err=%v", attempts.Load(), want, sum.SentSessions, err)
			}
		})
	}
}
