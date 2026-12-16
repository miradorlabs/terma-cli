package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func twoReviewProjects(t *testing.T, c *reviewCapture) (Options, *stubHistorySource) {
	t.Helper()
	src := numberedSessions("", 2, reviewNow)
	src.segments["s-01"][0].Cwd = initTestGitRepo(t, "https://github.com/org-a/app.git")
	src.segments["s-02"][0].Cwd = initTestGitRepo(t, "https://github.com/org-b/secret.git")
	st := twoOrgState(reviewNow, false)
	st.Profile = "default"
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	o := uploadOpts(t.TempDir(), st, srv, reviewNow, src)
	o.ReviewUploads = true
	o.UserIDFor = func(routing.Project, string) string { return "person" }
	o.ReviewRequest = uuid.NewString()
	o.Supervised = true
	return o, src
}

func TestReviewProjectLocalPasses(t *testing.T) {
	c := new(reviewCapture)
	o, src := twoReviewProjects(t, c)
	freezeThenCancel(t, o)
	src.files[0].CompanionReadError = "changed"
	o.Holdings = stubHoldings{errByProject: map[string]error{"project-b": errors.New("offline")}}
	for i := range 3 {
		sum, err := Upload(t.Context(), o)
		if err != nil || !sum.PendingReview || len(sum.ProjectIssues) != 1 || len(c.ends) != (i+1)/3 {
			t.Fatal(i, sum, err, c.ends)
		}
	}
	requireClose(t, o, c, 1, 0, 1)
	o.Holdings = stubHoldings{}
	if sum, err := Upload(t.Context(), o); err != nil || sum.PendingReview || len(c.ends) != 2 || sum.SentSessions != 1 {
		t.Fatal(sum, err, c.ends)
	}
	requireClose(t, o, c, 1, 1)
}

func TestReviewControlFairness(t *testing.T) {
	c := new(reviewCapture)
	o, _ := twoReviewProjects(t, c)
	var projects []string
	c.endResponse = func(w http.ResponseWriter, r *http.Request, n int) {
		project := r.Header.Get(sendas.ProjectHeader)
		projects = append(projects, project)
		if project == "project-b" || n <= 2 {
			w.Header().Set("Retry-After", "61")
			w.WriteHeader(429)
			return
		}
		w.WriteHeader(204)
	}
	if sum, err := Upload(t.Context(), o); err != nil || sum.SentSessions != 2 || len(c.ends) != 2 {
		t.Fatal(sum, err, c.ends)
	}
	o.Now = func() time.Time { return reviewNow.Add(2 * time.Minute) }
	o.ReviewAllowed = func() bool { return true }
	for range 3 {
		if err := RetryHistoryEnd(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	if len(projects) != 4 || projects[0] == projects[1] || projects[2] == projects[3] {
		t.Fatal(projects)
	}
	for i := range 2 {
		if !bytes.Equal(c.ends[i], c.ends[2]) && !bytes.Equal(c.ends[i], c.ends[3]) {
			t.Fatal("changed payload")
		}
	}
}

func TestReviewReplacementDoesNotSaveACK(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 0, reviewNow))
	var changed atomic.Bool
	o.ReviewAllowed = func() bool { return !changed.Load() }
	c.endResponse = func(w http.ResponseWriter, _ *http.Request, n int) {
		if n == 1 {
			changed.Store(true)
		}
		w.WriteHeader(204)
	}
	if _, err := Upload(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 1 {
		t.Fatal(err, c.ends)
	}
	changed.Store(false)
	if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 2 || !bytes.Equal(c.ends[0], c.ends[1]) {
		t.Fatal(err, c.ends)
	}
}

func TestReviewDataGenerationFence(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 1, reviewNow))
	var changed atomic.Bool
	o.ReviewAllowed = func() bool { return !changed.Load() }
	o.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressPlan {
			changed.Store(true)
		}
	}
	if _, err := Upload(t.Context(), o); err != nil || len(c.markers) != 0 || len(c.ends) != 0 {
		t.Fatal(err, c.markers, c.ends)
	}
	changed.Store(false)
	o.Progress = nil
	if _, err := Upload(t.Context(), o); err != nil || len(c.markers) != 1 || c.markers[0] == "" {
		t.Fatal(err, c.markers)
	}
}

func TestReviewCancelledEndReplay(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 0, reviewNow))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.endResponse = func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 {
			cancel()
			<-r.Context().Done()
			return
		}
		w.WriteHeader(204)
	}
	_, _ = Upload(ctx, o)
	o.ReviewAllowed = func() bool { return true }
	if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 2 || !bytes.Equal(c.ends[0], c.ends[1]) {
		t.Fatal(err, c.ends)
	}
}

func TestReviewStalledRelay(t *testing.T) {
	c := new(reviewCapture)
	o, _ := twoReviewProjects(t, c)
	var seen []string
	c.endResponse = func(w http.ResponseWriter, r *http.Request, n int) {
		seen = append(seen, r.Header.Get(sendas.ProjectHeader))
		switch n {
		case 1, 2:
			w.Header().Set("Retry-After", "61")
			w.WriteHeader(429)
		case 3:
			<-r.Context().Done()
		default:
			w.WriteHeader(204)
		}
	}
	if _, err := Upload(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	o.Now = func() time.Time { return reviewNow.Add(2 * time.Minute) }
	o.ReviewAllowed = func() bool { return true }
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		err := RetryHistoryEnd(ctx, o)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(seen) != 4 || seen[2] == seen[3] {
		t.Fatal(seen)
	}
}

func TestReviewConsentContinuity(t *testing.T) {
	for _, withdraw := range []bool{false, true} {
		c := new(reviewCapture)
		o, src := twoReviewProjects(t, c)
		src.files = src.files[:1]
		other := o.State.Projects[1]
		o.State.Projects = o.State.Projects[:1:1]
		original := o.State.Projects[0]
		freezeThenCancel(t, o)
		if _, err := o.State.Select(other); err != nil {
			t.Fatal(err)
		}
		o.State.ConsentGeneration++
		c.endResponse = func(w http.ResponseWriter, _ *http.Request, n int) {
			if n == 1 {
				w.Header().Set("Retry-After", "61")
				w.WriteHeader(429)
				return
			}
			w.WriteHeader(204)
		}
		if sum, err := Upload(t.Context(), o); err != nil || sum.SentSessions != 1 || len(c.ends) != 1 || len(c.markers) != 1 || c.markers[0] == "" {
			t.Fatal(sum, err, c.markers, c.ends)
		}
		o.ReviewAllowed = func() bool { return true }
		o.Now = func() time.Time { return reviewNow.Add(2 * time.Minute) }
		remove := o.State.Projects[1]
		if withdraw {
			remove = original
		}
		if !o.State.Deselect(remove.EnrollmentID) {
			t.Fatal("deselect")
		}
		o.State.ConsentGeneration++
		if withdraw {
			id, err := o.State.Select(original)
			if err != nil || id == original.EnrollmentID {
				t.Fatal(id, err)
			}
			o.State.ConsentGeneration++
		}
		if err := RetryHistoryEnd(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if withdraw && len(c.ends) != 1 || !withdraw && (len(c.ends) != 2 || !bytes.Equal(c.ends[0], c.ends[1])) {
			t.Fatal(withdraw, c.ends)
		}
	}
}

func TestReviewEmptyWithExpiredPeer(t *testing.T) {
	c := new(reviewCapture)
	o, src := twoReviewProjects(t, c)
	src.files = nil
	o.State.Projects[1].Policy.FetchedAt = time.Time{}
	if _, err := Upload(t.Context(), o); err != nil || len(c.ends) != 1 {
		t.Fatal(err, c.ends)
	}
	requireClose(t, o, c, 0, 0, 0, 0, 0, 0, 0)
}

func TestReviewLaterInventoriesDoNotResetPasses(t *testing.T) {
	c := new(reviewCapture)
	src := numberedSessions("", 4, reviewNow)
	o := reviewOptions(t, c, src)
	o.ReviewRequest = uuid.NewString()
	o.Supervised = true
	src.files = src.files[:1]
	freezeThenCancel(t, o)
	store, err := OpenStoreForUpload(o.StateDir, o.Account, o.Profile)
	if err != nil {
		t.Fatal(err)
	}
	var original uuid.UUID
	err = store.db.QueryRowContext(t.Context(), "SELECT run FROM review_runs WHERE closed=0").Scan(&original)
	if closeErr := store.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	src.files[0].CompanionReadError = "unreadable"
	for i := range 3 {
		src.files = src.files[:i+2]
		sum, err := Upload(t.Context(), o)
		if err != nil || sum.SentSessions != 1 || sum.PendingReview != (i < 2) {
			t.Fatal(i, sum, err)
		}
	}
	if len(c.ends) != 4 {
		t.Fatal(c.ends)
	}
	seen := map[uuid.UUID]bool{}
	for _, b := range c.ends {
		if len(b) != endLength {
			t.Fatal("invalid end", b)
		}
		id, err := uuid.FromBytes(b[1:17])
		if err != nil || seen[id] {
			t.Fatal("invalid or duplicate run", id, err)
		}
		seen[id] = true
		one := &reviewCapture{ends: [][]byte{b}}
		if id == original {
			requireClose(t, o, one, 1, 0, 1, 0, 0, 0)
		} else {
			requireClose(t, o, one, 1, 1, 0, 0, 0, 0)
		}
	}
	if !seen[original] {
		t.Fatal("missing original end")
	}
}

func TestReviewProjectThrottle(t *testing.T) {
	t.Run("inline", func(t *testing.T) { testReviewProjectThrottle(t, false) })
	t.Run("deferred", func(t *testing.T) { testReviewProjectThrottle(t, true) })
}

type reviewRetry func(string, time.Duration) error

func (r reviewRetry) OfflineDeferrals() int                             { return 0 }
func (r reviewRetry) Recovered()                                        {}
func (r reviewRetry) DeferRetry(state string, wait time.Duration) error { return r(state, wait) }

func testReviewProjectThrottle(t *testing.T, durable bool) {
	for _, blocked := range []string{"project-a", "project-b"} {
		for _, phase := range []string{"holdings", "data"} {
			t.Run(blocked+"/"+phase, func(t *testing.T) {
				c := new(reviewCapture)
				o, _ := twoReviewProjects(t, c)
				o.Transport.InfiniteThrottle = true
				o.Transport.InfiniteOffline = true
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				got := make(chan string, 1)
				c.endResponse = func(w http.ResponseWriter, r *http.Request, n int) {
					if n == 1 {
						got <- r.Header.Get(sendas.ProjectHeader)
					}
					w.WriteHeader(204)
				}
				if phase == "holdings" {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						b, _ := io.ReadAll(r.Body)
						project, id := "project-a", "s-01"
						if bytes.Contains(b, []byte("s-02")) {
							project, id = "project-b", "s-02"
						}
						w.Header().Set("Content-Type", "application/json")
						if project == blocked {
							w.Header().Set("Retry-After", "60")
							w.WriteHeader(429)
							_, _ = w.Write([]byte(`{"error":{"code":"THROTTLED","message":"wait"}}`))
							return
						}
						_, _ = fmt.Fprintf(w, `{"project_id":%q,"holdings":[{"source_system":"claude","session_id":%q}]}`, project, id)
					}))
					defer srv.Close()
					o.Holdings = &APIHoldingsChecker{ClientFor: historyAPIClient(srv), InfiniteThrottle: true, InfiniteOffline: true}
				} else {
					c.respond = func(w http.ResponseWriter, n int) {
						if c.projects[n-1] == blocked {
							w.Header().Set("Retry-After", "60")
							w.WriteHeader(429)
						}
					}
				}
				var deferred atomic.Int32
				if durable {
					o.Transport.Retry = reviewRetry(func(state string, wait time.Duration) error {
						if state != PauseStateThrottled || wait < time.Minute {
							t.Errorf("deferred %s %v", state, wait)
						}
						deferred.Add(1)
						return &TransientError{Err: errors.New("deferred")}
					})
					if h, ok := o.Holdings.(*APIHoldingsChecker); ok {
						h.Retry = o.Transport.Retry
					}
				}
				waited := false
				o.Transport.Sleep = func(ctx context.Context, d time.Duration) error {
					if d < time.Second {
						return nil
					}
					waited = true
					select {
					case p := <-got:
						if p == blocked {
							t.Error("blocked peer finished")
						}
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				sum, err := Upload(ctx, o)
				if err != nil || waited == durable || (deferred.Load() == 1) != durable || len(sum.ProjectIssues) != 1 || !sum.ProjectIssues[0].Retryable || len(c.ends) != 1 {
					t.Fatal(sum, err, waited, len(c.ends))
				}
				if phase == "holdings" {
					requireClose(t, o, c, 0, 0, 0, 0, 0, 0, 1)
				} else {
					requireClose(t, o, c, 1, 1)
				}
			})
		}
	}
}

func TestReviewShortRetryStaysInPass(t *testing.T) {
	for _, fault := range []string{"429", "reset"} {
		t.Run(fault, func(t *testing.T) {
			c := new(reviewCapture)
			o, _ := twoReviewProjects(t, c)
			o.Transport.InfiniteThrottle = true
			o.Transport.InfiniteOffline = true
			c.respond = func(w http.ResponseWriter, n int) {
				if n != 1 {
					return
				}
				if fault == "reset" {
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(429)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			sum, err := Upload(ctx, o)
			if err != nil || len(sum.ProjectIssues) != 0 || sum.SentSessions != 2 || len(c.ends) != 2 || len(c.markers) != 3 || c.markers[0] != c.markers[1] {
				t.Fatal(sum, err, c.markers)
			}
		})
	}
}
