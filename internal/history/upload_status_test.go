package history

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func TestFinishDelivery(t *testing.T) {
	for scenario, want := range map[string]int32{"blocked": 1, "empty": 1, "forbidden": 3, "page": 3, "expired": 0, "switched": 1, "uncollected": 0, "foreign": 0} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if scenario == "forbidden" && calls.Load() <= 2 {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if scenario == "page" && calls.Load() <= 2 {
					blockPage(http.StatusUnavailableForLegalReasons)(w)
					return
				}
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			now := storeNow
			opts := uploadOpts(t.TempDir(), twoOrgState(now, false), srv, now)
			opts.store = openTestStore(t, opts.StateDir)
			opts.Now = func() time.Time { return now }
			opts.StatusOutcome = func(Summary, error, backfillmeta.Status) (bool, bool) { return true, false }
			switched := scenario == "switched"
			opts.StatusAuth = func(bool) (routing.State, string, error) {
				if switched {
					return routing.State{Account: "other"}, "other", nil
				}
				return opts.State, "token", nil
			}
			opts.State.Projects = opts.State.Projects[:1]
			project := opts.State.Projects[0]
			switch scenario {
			case "uncollected":
				opts.State.Projects[0].Policy.CollectsNothing = true
			case "foreign":
				opts.AuthURL = "https://elsewhere.example"
				opts.State.Projects[0].AuthURL = "https://other.example"
			case "empty":
				opts.State.Projects = nil
			case "blocked", "expired":
				opts.State.Projects[0].SignInNeeded = true
			}
			s := uploadStatus{ID: "upload", Started: now.Add(-8 * 24 * time.Hour)}
			pending := s.finish(t.Context(), opts, &Summary{}, nil, nil, nil)
			switched = false
			if scenario == "forbidden" || scenario == "page" {
				if !pending || calls.Load() != 2 || len(opts.Transport.SignIn.(*fakeSignIn).refused) != 0 {
					t.Fatal("dropped the finish, or had the token rotated")
				}
			} else if scenario == "uncollected" || scenario == "foreign" {
				if pending || calls.Load() != 0 {
					t.Fatal("waited for an ineligible project")
				}
			} else if !pending || calls.Load() != 0 {
				t.Fatal("finish lost or posted before the project was active")
			}
			if scenario == "expired" {
				now = now.Add(7*24*time.Hour + time.Second)
			}
			project.Policy.FetchedAt = now
			opts.State.Projects = []routing.Project{project}
			for range 2 {
				if open, pending := beginUploadStatus(t.Context(), opts); open != nil || !pending.IsZero() || calls.Load() != want {
					t.Fatalf("expected closed upload after %d posts, got %d", want, calls.Load())
				}
			}
			if scenario == "expired" {
				dir, _ := daemon.Dir(opts.StateDir)
				output, err := os.ReadFile(filepath.Join(dir, daemon.LogFile))
				if err != nil || strings.Count(string(output), "dropped pending finish after 7 days") != 1 {
					t.Fatalf("unexpected log %q, err=%v", output, err)
				}
			}
		})
	}
}

func TestFinishRetriesPastAStalledReply(t *testing.T) {
	for _, stalled := range []int{http.StatusServiceUnavailable, http.StatusUnavailableForLegalReasons} {
		t.Run(http.StatusText(stalled), func(t *testing.T) {
			now := storeNow
			state := twoOrgState(now, false)
			var stalling, other atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(sendas.ProjectHeader) != state.Projects[0].ProjectID {
					if other.Add(1) == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				} else if stalling.Add(1) == 1 {
					w.Header().Set("Content-Type", "text/html")
					if stalled/100 == 4 {
						w.Header().Set("Retry-After", "5")
					}
					w.WriteHeader(stalled)
					_ = http.NewResponseController(w).Flush()
					<-r.Context().Done()
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			opts := uploadOpts(t.TempDir(), state, srv, now)
			opts.store = openTestStore(t, opts.StateDir)
			opts.Now = func() time.Time { return now }
			opts.StatusOutcome = func(Summary, error, backfillmeta.Status) (bool, bool) { return true, false }
			opts.StatusAuth = func(bool) (routing.State, string, error) { return opts.State, "token", nil }
			s := uploadStatus{ID: "upload", Started: now}
			if pending := s.finish(t.Context(), opts, &Summary{}, nil, nil, nil); pending || stalling.Load() != 2 || other.Load() != 2 {
				t.Fatalf("finish pending=%v after %d and %d posts, want both projects delivered by the second", pending, stalling.Load(), other.Load())
			}
		})
	}
}

func TestUploadStatusKilled(t *testing.T) {
	for _, scenario := range []string{"accepted", "rejected"} {
		t.Run(scenario, func(t *testing.T) {
			dir := os.Getenv("TERMA_TEST_KILL_UPLOAD")
			var logs atomic.Int32
			finished := make(chan statusEvent, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/historical/status" {
					var e statusEvent
					if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
						t.Error(err)
					} else if e.Kind == "finished" {
						finished <- e
					}
					w.WriteHeader(http.StatusNoContent)
				} else if dir != "" && scenario == "rejected" && logs.Add(1) == 1 {
					http.Error(w, `{"error":{"code":"INVALID","message":"bad schema"}}`, http.StatusBadRequest)
				}
			}))
			defer srv.Close()
			opts, stateDir := queueTestOpts(t, srv, 1, numberedSessions("", 4, time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)))
			opts.PlanFirst = true
			opts.StatusOutcome = func(Summary, error, backfillmeta.Status) (bool, bool) { return true, false }
			opts.StatusAuth = func(bool) (routing.State, string, error) { return opts.State, "token", nil }
			if dir != "" {
				opts.StateDir = dir
				opts.Progress = func(ev ProgressEvent) {
					if ev.Kind == ProgressSessionDone {
						p, err := os.FindProcess(os.Getpid())
						if err != nil || p.Kill() != nil {
							t.Error("failed to kill upload")
						}
					}
				}
				_, _ = Upload(t.Context(), opts)
				t.Fatal("upload survived kill")
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUploadStatusKilled$/^"+scenario+"$")
			cmd.Env = append(os.Environ(), "TERMA_TEST_KILL_UPLOAD="+stateDir, "TMPDIR="+t.TempDir())
			if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || runtime.GOOS != "windows" && cmd.ProcessState.Exited() {
				t.Fatalf("expected killed upload, got %v %s", err, out)
			}
			wantFailed := 0
			if scenario == "rejected" {
				wantFailed = 1
			}
			if st := loadQueueState(t, stateDir); len(st.Done) != 1 || len(st.Failed) != wantFailed {
				t.Fatalf("ledger at kill: done=%d failed=%d", len(st.Done), len(st.Failed))
			}
			if _, err := Upload(t.Context(), opts); err != nil || len(finished) != 1 {
				t.Fatalf("resume: finishes=%d err=%v", len(finished), err)
			}
			st, e := loadQueueState(t, stateDir), <-finished
			if len(st.Done) != 4-wantFailed || len(st.Failed) != wantFailed || e.Sent != len(st.Done) || e.Failed != len(st.Failed) || e.Total == nil || *e.Total != 4 || e.Issues == nil || *e.Issues != (wantFailed > 0) {
				data, _ := json.Marshal(e)
				t.Fatalf("ledger done=%d failed=%d, finished=%s", len(st.Done), len(st.Failed), data)
			}
		})
	}
}

func TestUploadStatusLedgerScope(t *testing.T) {
	opts := Options{store: openTestStore(t, t.TempDir()), State: twoOrgState(storeNow, false)}
	s := uploadStatus{Started: storeNow}
	for _, p := range opts.State.Projects {
		for _, at := range []time.Time{storeNow.Add(-time.Second), storeNow} {
			if err := opts.store.PutDone(p.EnrollmentID, p.ProjectID, SessionRecord{SessionID: at.String(), UpdatedAt: at}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := opts.store.PutFailed("removed", "old", FailedRecord{SessionID: "failed", FailedAt: storeNow}); err != nil {
		t.Fatal(err)
	}
	e, err := s.snapshot(opts)
	if err != nil || e.Sent != len(opts.State.Projects) || e.Failed != 0 {
		t.Fatalf("sent=%d failed=%d err=%v", e.Sent, e.Failed, err)
	}
}
