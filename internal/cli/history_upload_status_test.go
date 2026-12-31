package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type uploadNotice struct {
	Kind    string
	ID      string          `json:"upload_id"`
	Started time.Time       `json:"started_at"`
	Sent    int             `json:"sessions_sent"`
	Failed  int             `json:"sessions_failed"`
	Total   json.RawMessage `json:"sessions_total"`
	Issues  *bool           `json:"with_issues"`
}

func captureNotices(t *testing.T, fx *historyFixture, reply func(string, uploadNotice) int) {
	next := fx.srv.Config.Handler
	fx.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/historical/status" {
			next.ServeHTTP(w, r)
			return
		}
		n := uploadNotice{Sent: -1, Failed: -1}
		project := r.Header.Get(sendas.ProjectHeader)
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || project == "" || r.Header.Get("Authorization") != "Bearer "+fakeUserToken("u-1") {
			t.Error("invalid status headers")
		}
		if json.NewDecoder(r.Body).Decode(&n) != nil || n.Sent < 0 || n.Failed < 0 || len(n.ID) != 36 || n.Started.IsZero() || n.Started.Location() != time.UTC || (n.Issues != nil) != (n.Kind == "finished") {
			t.Error("invalid status request")
		}
		w.WriteHeader(reply(project, n))
	})
}

func waitNotices(t *testing.T, arrived <-chan struct{}, count int) {
	t.Helper()
	for range count {
		select {
		case <-arrived:
		case <-time.After(time.Second):
			t.Error("missing status request")
			return
		}
	}
}

func TestUploadStatusFullSelection(t *testing.T) {
	for _, code := range []int{204, 404} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			fx := newHistoryFixture(t)
			var mu sync.Mutex
			events := map[string][]uploadNotice{}
			release := make(chan struct{})
			arrived := make(chan struct{}, 4)
			defer close(release)
			captureNotices(t, fx, func(p string, n uploadNotice) int {
				mu.Lock()
				events[n.Kind+p] = append(events[n.Kind+p], n)
				first := len(events[n.Kind+p]) == 1
				mu.Unlock()
				if n.Kind == "progress" || n.Kind == "started" {
					arrived <- struct{}{}
					<-release
					return 503
				}
				if p == "project-a" && first {
					waitNotices(t, arrived, 4)
				}
				return code
			})
			for _, flags := range [][]string{{"--dry-run"}, {"--since", "1h"}, {"--harness", "claude", "--active-window", "12h"}} {
				if _, _, err := (termaRun{}).exec(t, append([]string{"history", "upload"}, flags...)...); err != nil {
					t.Fatal(err)
				}
			}
			mu.Lock()
			if len(events) != 0 {
				t.Error("partial upload reported status")
			}
			mu.Unlock()
			for range 2 {
				if _, _, err := within(2*time.Second).exec(t, "history", "upload", "--json-stream"); err != nil {
					t.Fatal(err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			var id string
			for _, p := range []string{"project-a", "project-b"} {
				for _, kind := range []string{"started", "progress", "finished"} {
					ns := events[kind+p]
					want := 1
					if kind == "finished" && code == http.StatusNotFound {
						want = 2
					}
					if len(ns) != want {
						t.Fatalf("%s %s requests=%d, want %d", p, kind, len(ns), want)
					}
					n := ns[want-1]
					if id == "" {
						id = n.ID
					}
					if kind == "started" && n.Total != nil || kind != "started" && string(n.Total) != "2" {
						t.Errorf("unexpected %s total=%s", kind, n.Total)
					}
					if n.ID != id || kind == "finished" && (n.Sent != 2 || n.Failed != 0 || *n.Issues) || kind == "progress" && n.Sent != 1 {
						t.Errorf("unexpected %s counts sent=%d total=%s", kind, n.Sent, n.Total)
					}
				}
			}
		})
	}
}

func TestUploadStatusDesktopWindow(t *testing.T) {
	for _, tc := range []struct {
		window, harness string
		report          bool
	}{
		{"3650d", "claude,codex", true}, {"3650d", "claude", false}, {"90d", "claude,codex", false},
		{"7d", "", false}, {"30d", "", false}, {"90d", "", false}, {"3649d", "", false},
		{"3650d", "", true}, {"3651d", "", true}, {"all", "", true},
		{"87600h", "", false}, {"2000-01-01", "", false},
	} {
		t.Run(tc.window+tc.harness, func(t *testing.T) {
			fx := newHistoryFixture(t)
			started := make(chan struct{}, 2)
			var finished atomic.Int32
			captureNotices(t, fx, func(_ string, n uploadNotice) int {
				if !tc.report {
					t.Errorf("unexpected %s for %s", n.Kind, tc.window)
				} else if n.Kind == "started" {
					started <- struct{}{}
				} else if n.Kind == "finished" {
					waitNotices(t, started, 1)
					finished.Add(1)
				}
				return http.StatusNoContent
			})
			args := []string{"history", "upload", "--env", "dev", "--since", tc.window}
			if tc.harness != "" {
				args = append(args, "--harness", tc.harness, "--expect-user", "u-1", "--json-stream")
			} else {
				args = append(args, "--json-stream", "--expect-user", "u-1")
			}
			if _, _, err := (termaRun{}).exec(t, args...); err != nil {
				t.Fatal(err)
			}
			if tc.report && finished.Load() != 2 {
				t.Fatalf("finished=%d, want one per project", finished.Load())
			}
		})
	}
}

func TestUploadStatusEmptyPlan(t *testing.T) {
	fx := newHistoryFixture(t)
	var finishes atomic.Int32
	captureNotices(t, fx, func(_ string, n uploadNotice) int {
		if n.Kind == "finished" && string(n.Total) == "0" {
			finishes.Add(1)
		}
		return 204
	})
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--json-stream", "--active-window", "12h"); err != nil || finishes.Load() != 2 {
		t.Fatalf("finishes with zero total=%d err=%v", finishes.Load(), err)
	}
}

func TestUploadStatusResume(t *testing.T) {
	fx := newHistoryFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan uploadNotice, 6)
	ready := make(chan struct{}, 6)
	finished := make(chan uploadNotice, 4)
	captureNotices(t, fx, func(_ string, n uploadNotice) int {
		switch n.Kind {
		case "started":
			started <- n
			ready <- struct{}{}
		case "finished":
			finished <- n
		}
		return 204
	})
	fx.answer(func(f *historyFixture) {
		interrupt := sync.OnceFunc(func() { waitNotices(t, ready, 2); cancel() })
		f.onLogs = func(string) { interrupt() }
	})
	if _, err := execWith(t, ctx, io.Discard, "history", "upload", "--json-stream"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancellation, got %v", err)
	}
	if len(started) != 2 || len(finished) != 0 {
		t.Fatalf("interrupted started=%d finished=%d", len(started), len(finished))
	}
	first := <-started
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--harness", "claude"); err != nil {
		t.Fatal(err)
	}
	if len(finished) != 0 {
		t.Fatal("filtered resume finished a full upload")
	}
	if err := os.Chtimes(fx.cxPath, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (termaRun{}).exec(t, "history", "upload"); err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || len(finished) != 2 {
		t.Fatal("active-only resume did not finish exactly once per project")
	}
	for range 2 {
		if n := <-finished; n.ID != first.ID || n.Started != first.Started || n.Total != nil || *n.Issues {
			t.Error("resume changed identity, invented a plan or reported issues")
		}
	}
}

func TestUploadStatusPending(t *testing.T) {
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(code), func(t *testing.T) { testUploadStatusPending(t, code) })
	}
}

func TestUploadStatusBackgroundWindow(t *testing.T) {
	testUploadStatusPending(t, http.StatusServiceUnavailable, "--since", "3650d")
}

func testUploadStatusPending(t *testing.T, code int, flags ...string) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	var refreshed atomic.Bool
	fx.answer(func(f *historyFixture) {
		f.refreshStatus = http.StatusServiceUnavailable
		f.onRefresh = func(context.Context) { refreshed.Store(true) }
	})
	var mu sync.Mutex
	var attempts []uploadNotice
	var accepted int
	captureNotices(t, fx, func(p string, n uploadNotice) int {
		if n.Kind == "finished" {
			mu.Lock()
			defer mu.Unlock()
			if p == "project-b" {
				accepted++
				return 204
			}
			attempts = append(attempts, n)
			if len(attempts) <= 2 {
				return code
			}
		}
		return 204
	})
	if _, _, err := (termaRun{}).exec(t, append([]string{"history", "upload", "--background"}, flags...)...); err != nil {
		t.Fatal(err)
	}
	before, err := auth.LoadCredential(fx.cfgDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	for i, state := range []string{backfillmeta.StateDeferredRetry, backfillmeta.StateComplete} {
		start := time.Now()
		_, _, err := termaRun{}.exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", "1")
		if elapsed := time.Since(start); elapsed > 5*time.Second || refreshed.Load() {
			t.Fatalf("finish took %s, attempted refresh=%t", elapsed, refreshed.Load())
		}
		after, loadErr := auth.LoadCredential(fx.cfgDir, config.DefaultProfile)
		if loadErr != nil || !after.RetiredAt.IsZero() || before.AccessToken != after.AccessToken || before.RefreshToken != after.RefreshToken {
			t.Fatal("status delivery changed sign-in")
		}
		if code, _ := exitCodeOf(err); i == 0 && code != ExitRetryDeferred || i == 1 && err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
		st, err := testApp.historyBackfillStatus(t.Context())
		if err != nil || st.State != state || st.Queued != (i == 0) {
			t.Fatalf("state=%s queued=%t err=%v", st.State, st.Queued, err)
		}
		if i == 0 {
			if time.Until(st.NextAttemptAt) < 14*time.Minute || !strings.Contains(st.LastError, "finish") {
				t.Fatalf("expected scheduled finish: %+v", st)
			}
			job, _, _ := backfillmeta.LoadJob(fx.stateDir, fx.account, config.DefaultProfile)
			if err := backfillmeta.SetWait(fx.stateDir, job, "", time.Time{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if accepted != 1 || len(attempts) != 3 || attempts[2].ID != attempts[0].ID || attempts[0].Sent != 2 || attempts[2].Sent != 2 {
		t.Fatalf("finish attempts=%d, want two in-run and one on restart with original counts", len(attempts))
	}
}

func TestUploadStatusRetiredThenResume(t *testing.T) {
	fx := newHistoryFixture(t)
	if err := auth.MarkRetired(fx.cfgDir, config.DefaultProfile, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--active-window", "12h"); err != nil {
		t.Fatal(err)
	}
	cred := storedSession(&fakeAuth{srv: fx.srv})
	if err := saveSignIn(fx.cfgDir, cred); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []int
	captureNotices(t, fx, func(p string, n uploadNotice) int {
		if n.Kind == "finished" && p == "project-a" {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, n.Sent)
			switch len(sent) {
			case 1:
				return 503
			case 2:
				return 401
			}
		}
		return 204
	})
	for range 2 {
		if _, _, err := (termaRun{}).exec(t, "history", "upload"); err != nil {
			t.Fatal(err)
		}
	}
	got, err := auth.LoadCredential(fx.cfgDir, config.DefaultProfile)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || got.Account() != cred.Account() || got.RefreshToken != cred.RefreshToken || !slices.Equal(sent, []int{2, 2, 2}) {
		t.Fatalf("expected retry with unchanged sign-in, counts=%v", sent)
	}
}

func TestUploadStatusForegroundLeftovers(t *testing.T) {
	for _, sum := range []history.Summary{{UnreadableRoots: 1}, {RetryableDiscoveryBlocked: 1}, {SkippedSessions: map[string]int{history.SkipUnreadable: 1, history.SkipActive: 1}}} {
		if done, issues := uploadStatusOutcome(sum, nil, backfillmeta.Status{}); !done || !issues {
			t.Errorf("expected completion with issues for %+v", sum)
		}
	}
}

func TestUploadStatusForegroundCounts(t *testing.T) {
	for _, scenario := range []string{"resume", "retry", "narrow"} {
		t.Run(scenario, func(t *testing.T) { testForegroundCounts(t, scenario) })
	}
}

func testForegroundCounts(t *testing.T, scenario string) {
	fx := newHistoryFixture(t)
	fx.answer(func(f *historyFixture) { f.logsStatus = map[string]int{"project-a": http.StatusBadRequest} })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var finishes atomic.Int32
	wantFailed := 1
	if scenario == "retry" {
		wantFailed = 0
	}
	captureNotices(t, fx, func(_ string, n uploadNotice) int {
		if n.Kind == "finished" {
			if n.Sent != 2-wantFailed || n.Failed != wantFailed || !*n.Issues || string(n.Total) != "2" {
				t.Errorf("sent=%d failed=%d issues=%t total=%s", n.Sent, n.Failed, *n.Issues, n.Total)
			}
			finishes.Add(1)
		}
		return 204
	})
	w := &hookWriter{fn: func(p []byte) (int, error) {
		if strings.Contains(string(p), `"type":"session_failed"`) {
			cancel()
		}
		return len(p), nil
	}}
	if _, err := execWith(t, ctx, w, "history", "upload", "--json-stream"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancellation, got %v", err)
	}
	args := []string{"history", "upload", "--json-stream"}
	if scenario == "narrow" {
		if _, _, err := (termaRun{}).exec(t, "history", "upload", "--since", "30d"); err != nil || finishes.Load() != 0 {
			t.Fatalf("narrowed run finishes=%d err=%v", finishes.Load(), err)
		}
	}
	if scenario == "retry" {
		fx.answer(func(f *historyFixture) { f.logsStatus = nil })
		args = append(args, "--retry-failed")
	}
	if _, _, err := (termaRun{}).exec(t, args...); err != nil || finishes.Load() != 2 {
		t.Fatalf("whole-upload finishes=%d err=%v", finishes.Load(), err)
	}
}

func TestUploadStatusNarrowRetry(t *testing.T) {
	fx := newHistoryFixture(t)
	var attempts atomic.Int32
	captureNotices(t, fx, func(p string, n uploadNotice) int {
		if n.Kind == "finished" && p == "project-a" && attempts.Add(1) <= 2 {
			return 503
		}
		return 204
	})
	for _, window := range []string{"all", "90d"} {
		if _, _, err := (termaRun{}).exec(t, "history", "upload", "--since", window, "--json-stream"); err != nil {
			t.Fatal(err)
		}
	}
	if attempts.Load() != 3 {
		t.Fatalf("finish attempts=%d", attempts.Load())
	}
}
