package delivery

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type refusingIngest struct {
	mu     sync.Mutex
	answer func(body string) int
	posts  int
	got    map[string]int
}

type spoolRun struct {
	m      *routedMachine
	ingest *refusingIngest
	r      Router
	cfg    *config.Config
	enr    string
	now    time.Time
}

func newSpoolRun(t *testing.T, answer func(string) int) *spoolRun {
	t.Helper()
	m := newRoutedMachine(t)
	enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{orgProject("org-a", "project-a", "github.com/acme/app")}, nil)
	ingest := &refusingIngest{answer: answer, got: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ingest.mu.Lock()
		defer ingest.mu.Unlock()
		ingest.posts++
		code := ingest.answer(string(body))
		if code == http.StatusOK {
			for part := range strings.SplitSeq(string(body), `"stringValue":"ev-`) {
				name, _, _ := strings.Cut(part, `"`)
				ingest.got["ev-"+name]++
			}
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	run := &spoolRun{m: m, ingest: ingest, enr: enr["project-a"], now: time.Now()}
	run.r = m.router(&fakeSignIn{account: aliceLane, token: "tok"})
	run.r.now = func() time.Time { return run.now }
	run.cfg = &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}
	return run
}

func (run *spoolRun) queue(names ...string) {
	for _, name := range names {
		e := routedEvent(aliceLane, config.DefaultProfile, run.enr, "github.com/acme/app", semconv.TermaToolCallEvent)
		e.Time = run.now
		e.SessionID = name
		run.m.queueRaw(e)
	}
}

func (run *spoolRun) hooks(t *testing.T, d time.Duration, each func(i int)) {
	t.Helper()
	for i := range int(d / (10 * time.Minute)) {
		if each != nil {
			each(i)
		}
		run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
		run.now = run.now.Add(10 * time.Minute)
	}
}

func (run *spoolRun) losses(t *testing.T) map[string]int {
	t.Helper()
	l, err := spool.ReadLosses(filepath.Join(run.m.state, spool.Dir), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return l.Counts
}

func (run *spoolRun) answer(answer func(string) int) {
	run.ingest.mu.Lock()
	defer run.ingest.mu.Unlock()
	run.ingest.answer = answer
}

func (run *spoolRun) delivered(name string) int {
	run.ingest.mu.Lock()
	defer run.ingest.mu.Unlock()
	return run.ingest.got[name]
}

func TestAHookEventTheServerKeepsRefusingDoesNotBlockTheOthers(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			t.Parallel()
			run := newSpoolRun(t, func(body string) int {
				if strings.Contains(body, "ev-bad") {
					return code
				}
				return http.StatusOK
			})
			run.queue("ev-bad-1", "ev-bad-2", "ev-1", "ev-2", "ev-3", "ev-4")
			run.hooks(t, time.Hour, nil)
			for _, name := range []string{"ev-1", "ev-2", "ev-3", "ev-4"} {
				if n := run.delivered(name); n != 1 {
					t.Errorf("%s delivered %d times in an hour, want once", name, n)
				}
			}
			if run.m.pending() != 2 {
				t.Fatalf("%d events wait, want the refused two alone", run.m.pending())
			}

			run.queue("ev-5")
			run.hooks(t, 10*time.Minute, nil)
			if run.delivered("ev-5") != 1 {
				t.Error("a new event waits behind the refused ones")
			}

			run.hooks(t, 28*time.Hour, func(int) { run.queue("ev-live") })
			if run.m.pending() != 2 || len(run.losses(t)) != 0 {
				t.Fatalf("after 28 hours: %d pending, losses %v; want both events kept", run.m.pending(), run.losses(t))
			}
			run.answer(func(string) int { return http.StatusOK })
			run.hooks(t, 2*time.Hour, nil)
			if run.m.pending() != 0 || run.delivered("ev-bad-1") != 1 || run.delivered("ev-bad-2") != 1 {
				t.Fatalf("%d pending once the server takes them, want each delivered once", run.m.pending())
			}
		})
	}
}

func TestALongOutageKeepsEveryHookEvent(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			t.Parallel()
			run := newSpoolRun(t, func(string) int { return code })
			names := []string{}
			run.hooks(t, 4*24*time.Hour, func(i int) {
				if i < 60 {
					names = append(names, "ev-"+time.Duration(i).String())
					run.queue(names[i])
				}
			})
			if n := run.ingest.posts; n > 4*24*12 {
				t.Errorf("%d requests in a four-day outage, over 12 an hour", n)
			}
			run.answer(func(string) int { return http.StatusOK })
			run.hooks(t, 2*time.Hour, nil)
			for _, name := range names {
				if n := run.delivered(name); n != 1 {
					t.Errorf("%s delivered %d times after the outage, want once", name, n)
				}
			}
			if run.m.pending() != 0 || len(run.losses(t)) != 0 {
				t.Fatalf("%d pending, losses %v", run.m.pending(), run.losses(t))
			}
		})
	}
}

func (run *spoolRun) failOnce(t *testing.T) {
	t.Helper()
	run.answer(func(string) int { return http.StatusInternalServerError })
	run.hooks(t, 10*time.Minute, nil)
	run.now = run.now.Add(time.Hour)
	run.ingest.mu.Lock()
	run.ingest.posts = 0
	run.ingest.mu.Unlock()
}

func TestTheSearchForARefusedEventIsBounded(t *testing.T) {
	names := make([]string, 200)
	for i := range names {
		names[i] = fmt.Sprintf("ev-%03d", i)
	}
	for name, tc := range map[string]struct {
		most  int
		serve func(post int, body string) int
	}{
		"nothing is accepted": {1 + barrenLimit, func(int, string) int { return http.StatusServiceUnavailable }},
		"it fails after a success": {1 + searchLimit, func(post int, _ string) int {
			if post == 2 {
				return http.StatusOK
			}
			return http.StatusServiceUnavailable
		}},
		"every other event is refused": {1 + searchLimit, func(_ int, body string) int {
			for i := 0; i < len(names); i += 2 {
				if strings.Contains(body, names[i]) {
					return http.StatusInternalServerError
				}
			}
			return http.StatusOK
		}},
	} {
		t.Run(name, func(t *testing.T) {
			run := newSpoolRun(t, nil)
			run.queue(names...)
			run.failOnce(t)
			run.answer(func(body string) int { return tc.serve(run.ingest.posts, body) })
			run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
			if n := run.ingest.posts; n > tc.most {
				t.Errorf("%d requests in one pass, want at most %d", n, tc.most)
			}
			got := 0
			for _, name := range names {
				got += run.delivered(name)
			}
			if got+run.m.pending() != len(names) {
				t.Errorf("%d delivered and %d kept, want %d together", got, run.m.pending(), len(names))
			}
		})
	}
}

func TestAFewRefusedEventsAheadDoNotHoldTheRest(t *testing.T) {
	run := newSpoolRun(t, func(body string) int {
		if strings.Contains(body, "ev-bad") {
			return http.StatusInternalServerError
		}
		return http.StatusOK
	})
	run.queue("ev-bad-1", "ev-bad-2", "ev-bad-3", "ev-good")
	run.hooks(t, 2*time.Hour, nil)
	if run.delivered("ev-good") != 1 || run.m.pending() != 3 {
		t.Fatalf("the good event was delivered %d times, %d pending", run.delivered("ev-good"), run.m.pending())
	}
}

func TestEverySplitRequestChecksWhereItMayGo(t *testing.T) {
	for name, change := range map[string]func(*spoolRun, *fakeSignIn){
		"another account signs in": func(_ *spoolRun, s *fakeSignIn) { s.switchTo(bobLane) },
		"the project is left": func(run *spoolRun, _ *fakeSignIn) {
			run.m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error { s.Projects = nil; return nil })
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := newSpoolRun(t, nil)
			signIn := &fakeSignIn{account: aliceLane, token: "tok"}
			run.r.SignIn = signIn
			run.queue("ev-1", "ev-2", "ev-3", "ev-4")
			run.failOnce(t)
			run.answer(func(string) int {
				change(run, signIn)
				return http.StatusInternalServerError
			})
			run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
			if n := run.ingest.posts; n != 1 {
				t.Fatalf("%d requests, want none after the change", n)
			}
		})
	}
}

func TestARefusedSignInDuringTheSearchIsReported(t *testing.T) {
	run := newSpoolRun(t, nil)
	signIn := &fakeSignIn{account: aliceLane, token: "tok"}
	run.r.SignIn = signIn
	run.queue("ev-1", "ev-2", "ev-3", "ev-4")
	run.failOnce(t)
	run.answer(func(string) int {
		return []int{http.StatusInternalServerError, http.StatusOK, http.StatusUnauthorized}[min(run.ingest.posts, 3)-1]
	})
	res := run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if res.Err == nil || len(res.Failures) != 1 || len(signIn.refused) != 1 {
		t.Errorf("err %v, %d failures, %d refused tokens; want the 401 reported once", res.Err, len(res.Failures), len(signIn.refused))
	}
	if res.Sent != 2 || run.m.pending() != 2 || run.ingest.posts != 3 {
		t.Errorf("%d sent, %d pending after %d requests, want 2, 2 and 3", res.Sent, run.m.pending(), run.ingest.posts)
	}
}
