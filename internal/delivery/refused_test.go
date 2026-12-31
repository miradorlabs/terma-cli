package delivery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type refusingIngest struct {
	mu     sync.Mutex
	answer func(body string) int
	posts  int
	got    map[string]int
	delay  string
	bodies []string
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
		ingest.bodies = append(ingest.bodies, string(body))
		if ingest.delay != "" {
			w.Header().Set("Retry-After", ingest.delay)
		}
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

func (run *spoolRun) queue(names ...string) { run.queueSized(0, names...) }

func (run *spoolRun) queueSized(size int, names ...string) {
	for _, name := range names {
		e := routedEvent(aliceLane, config.DefaultProfile, run.enr, "github.com/acme/app", semconv.TermaToolCallEvent)
		e.Time = run.now
		e.SessionID = name
		if size > 0 {
			e.Attrs = map[string]any{"terma.tool.output": strings.Repeat("x", size)}
		}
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
	names := eventNames(200)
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

func eventNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("ev-%03d", i)
	}
	return names
}

func (run *spoolRun) markRefused(t *testing.T, names ...string) {
	t.Helper()
	run.queue(names...)
	path := filepath.Join(run.m.state, spool.Dir, spool.EventsFile)
	events, err := run.m.spool.Peek(len(names))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	for i := range events {
		events[i].RefusedAt = run.now.Add(-2 * time.Hour)
	}
	run.m.queueRaw(events...)
}

func TestAnEventThatMayNoLongerBeSentIsNotQueuedAgain(t *testing.T) {
	run := newSpoolRun(t, nil)
	run.queue("ev-1", "ev-2", "ev-3", "ev-4")
	run.failOnce(t)
	run.answer(func(string) int {
		if run.ingest.posts == 1 {
			run.m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
				s.ApplyOrgAccessLost("org-a", routedAuth, map[string]int64{run.enr: 0}, run.now)
				return nil
			})
		}
		return http.StatusInternalServerError
	})
	res := run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if run.ingest.posts != 1 || res.Discarded != 4 || run.m.pending() != 0 {
		t.Errorf("%d requests, %d discarded, %d pending; want 1, 4 and none", run.ingest.posts, res.Discarded, run.m.pending())
	}
}

func TestARefusedEventIsDiscardedWithoutWaitingForItsNextTry(t *testing.T) {
	run := newSpoolRun(t, func(body string) int {
		if strings.Contains(body, "ev-bad") {
			return http.StatusInternalServerError
		}
		return http.StatusOK
	})
	run.queue("ev-bad-1", "ev-1")
	run.hooks(t, time.Hour, nil)
	if run.m.pending() != 1 {
		t.Fatalf("%d pending, want the refused event", run.m.pending())
	}
	run.m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
		s.ApplyOrgAccessLost("org-a", routedAuth, map[string]int64{run.enr: 0}, run.now)
		return nil
	})
	if res := run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0); res.Discarded != 1 || run.m.pending() != 0 {
		t.Errorf("%d discarded and %d pending after access was lost, want 1 and none", res.Discarded, run.m.pending())
	}
}

func TestConsentWithdrawnDuringTheSearchCoversTheNextRequest(t *testing.T) {
	run := newSpoolRun(t, nil)
	var consented atomic.Bool
	consented.Store(true)
	run.r.Consent = func(string, hookrun.Consent) bool { return consented.Load() }
	for range 4 {
		e := routedEvent(aliceLane, config.DefaultProfile, run.enr, "github.com/acme/app", semconv.TermaToolCallEvent)
		e.Time = run.now
		e.Attrs[semconv.GenAIMainAgentNameKey] = "codex"
		e.Attrs[semconv.GenAIToolCallArgumentsKey] = "PRIVATE"
		run.m.queueRaw(e)
	}
	run.failOnce(t)
	run.ingest.bodies = nil
	run.answer(func(string) int { consented.Store(false); return http.StatusInternalServerError })
	run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if len(run.ingest.bodies) < 2 || !strings.Contains(run.ingest.bodies[0], "PRIVATE") {
		t.Fatalf("%d requests, want a search that starts with the content", len(run.ingest.bodies))
	}
	for _, body := range run.ingest.bodies[1:] {
		if strings.Contains(body, "PRIVATE") {
			t.Error("a request after consent was withdrawn still carries the content")
		}
	}
}

func TestRefusedEventsTakeTurns(t *testing.T) {
	run := newSpoolRun(t, func(body string) int {
		if strings.Contains(body, "ev-004") {
			return http.StatusOK
		}
		return http.StatusInternalServerError
	})
	run.markRefused(t, eventNames(5)...)
	for range 2 {
		run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
		run.now = run.now.Add(61 * time.Minute)
	}
	if run.delivered("ev-004") != 1 || run.m.pending() != 4 {
		t.Errorf("the fifth event was delivered %d times, %d pending; want it tried on the second pass", run.delivered("ev-004"), run.m.pending())
	}
}

func TestEveryRequestOfAFlushCountsTowardsTheLimit(t *testing.T) {
	names := eventNames(204)
	run := newSpoolRun(t, func(string) int { return http.StatusServiceUnavailable })
	run.markRefused(t, names...)
	run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if n := run.ingest.posts; n > barrenLimit {
		t.Errorf("%d requests for events all refused before, want at most %d", n, barrenLimit)
	}

	run = newSpoolRun(t, func(string) int { return http.StatusServiceUnavailable })
	run.markRefused(t, names[:4]...)
	run.queue(names[4:200]...)
	run.failOnce(t)
	run.answer(func(string) int {
		if run.ingest.posts == 2 {
			return http.StatusOK
		}
		return http.StatusServiceUnavailable
	})
	run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if n := run.ingest.posts; n > 1+searchLimit {
		t.Errorf("%d requests in one flush, want at most %d", n, 1+searchLimit)
	}
}

func TestAServerThatAsksToWaitIsNotSearched(t *testing.T) {
	run := newSpoolRun(t, nil)
	run.queue(eventNames(8)...)
	run.failOnce(t)
	run.ingest.delay = "90"
	run.answer(func(string) int { return http.StatusServiceUnavailable })
	run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if n := run.ingest.posts; n != 1 || run.m.pending() != 8 {
		t.Errorf("%d requests and %d pending, want 1 and 8", n, run.m.pending())
	}
}

func TestAFailedSignInKeepsTheHourOfTheLastRefusal(t *testing.T) {
	run := newSpoolRun(t, func(string) int { return http.StatusUnauthorized })
	run.markRefused(t, "ev-1")
	run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	run.answer(func(string) int { return http.StatusOK })
	run.now = run.now.Add(time.Minute)
	run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if n := run.delivered("ev-1"); n != 1 {
		t.Errorf("delivered %d times a minute after the sign-in was renewed, want once", n)
	}
}

func TestARefusedEventIsReportedAsAFailure(t *testing.T) {
	run := newSpoolRun(t, func(string) int { return http.StatusInternalServerError })
	run.markRefused(t, "ev-1")
	res := run.r.Flush(t.Context(), run.m.spool, run.cfg, true, 0)
	if res.Err == nil || len(res.Failures) != 1 || !res.Failures[0].RetryAt.IsZero() || !run.m.spool.RetryAt(retryDest(run.enr)).IsZero() {
		t.Errorf("err %v, failures %+v; want the refusal reported and the project not held back", res.Err, res.Failures)
	}
}

func TestAcceptedRetriesShareTheLimitOfTheFlush(t *testing.T) {
	names := eventNames(204)
	run := newSpoolRun(t, func(string) int { return http.StatusOK })
	run.markRefused(t, names...)
	run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if n := run.ingest.posts; n != searchLimit || run.m.pending() != len(names)-searchLimit {
		t.Errorf("%d requests and %d pending, want %d and the rest", n, run.m.pending(), searchLimit)
	}
}

func TestABatchThatWasOnlyTooLargeIsNoFailure(t *testing.T) {
	names := eventNames(201)
	run := newSpoolRun(t, nil)
	run.queue(names...)
	run.failOnce(t)
	run.answer(func(body string) int {
		if strings.Count(body, `"stringValue":"ev-`) > 50 {
			return http.StatusRequestEntityTooLarge
		}
		return http.StatusOK
	})
	res := run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if res.Err != nil || res.Sent != len(names) || run.m.pending() != 0 {
		t.Errorf("err %v, %d sent, %d pending; want all %d sent", res.Err, res.Sent, run.m.pending(), len(names))
	}
}

func TestABatchOverTheServersSizeLimitArrivesInParts(t *testing.T) {
	const limit = 4 << 20
	for name, tc := range map[string]struct {
		events, size int
		tooLarge     string
	}{
		"200 events of 22 KiB":                 {events: 200, size: 22 << 10},
		"200 events of 60 KiB":                 {events: 200, size: 60 << 10},
		"one event of 5 MiB among 40 of 1 KiB": {events: 40, size: 1 << 10, tooLarge: "ev-020"},
	} {
		t.Run(name, func(t *testing.T) {
			run := newSpoolRun(t, func(body string) int {
				if len(body) > limit {
					return http.StatusBadRequest
				}
				return http.StatusOK
			})
			names, want := eventNames(tc.events), 0
			if tc.tooLarge != "" {
				want = 1
			}
			for _, n := range names {
				size := tc.size
				if n == tc.tooLarge {
					size = 5 << 20
				}
				run.queueSized(size, n)
			}
			run.hooks(t, 2*time.Hour, nil)
			for _, n := range names {
				sent := 1
				if n == tc.tooLarge {
					sent = 0
				}
				if got := run.delivered(n); got != sent {
					t.Errorf("%s arrived %d times, want %d", n, got, sent)
				}
			}
			if got := run.m.pending(); got != want {
				t.Errorf("%d events wait, want %d", got, want)
			}
		})
	}
}

func TestAPartlyAcceptedFlushKeepsTheGrowingWait(t *testing.T) {
	run := newSpoolRun(t, nil)
	run.queue("ev-000", "ev-001")
	run.failOnce(t)
	run.answer(func(body string) int {
		switch {
		case !strings.Contains(body, "ev-001"):
			return http.StatusOK
		case strings.Contains(body, "ev-000"):
			return http.StatusInternalServerError
		}
		return http.StatusTooManyRequests
	})
	res := run.r.Flush(t.Context(), run.m.spool, run.cfg, false, 0)
	if run.ingest.posts != 3 || res.Sent != 1 || run.m.pending() != 1 {
		t.Fatalf("%d requests, %d sent, %d pending; want 3, 1 and 1", run.ingest.posts, res.Sent, run.m.pending())
	}
	if len(res.Failures) != 1 || res.Failures[0].RetryAt.Sub(run.now) < 55*time.Second {
		t.Errorf("failures %+v, want the next try about 60 s later", res.Failures)
	}
}

func TestAnEventRefusedInAnOutageArrivesBesideOneAlwaysRefused(t *testing.T) {
	names := eventNames(201)
	big := names[200]
	run := newSpoolRun(t, nil)
	run.queue(names[:200]...)
	run.queueSized(5<<20, big)
	requests := 0
	run.answer(func(body string) int {
		if requests++; requests <= 5 {
			return http.StatusServiceUnavailable
		}
		if len(body) > 4<<20 {
			return http.StatusBadRequest
		}
		return http.StatusOK
	})
	run.hooks(t, 5*time.Hour, nil)
	for _, n := range names[:200] {
		if got := run.delivered(n); got != 1 {
			t.Errorf("%s arrived %d times", n, got)
		}
	}
	if got := run.m.pending(); got != 1 {
		t.Errorf("%d events wait, want the big one alone", got)
	}
}

func TestASlowSearchLeavesTimeForOtherProjects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		out := shipBy(ctx, func(ctx context.Context, events []spool.Event) ([]spool.Event, error) {
			select {
			case <-ctx.Done():
				return events, ctx.Err()
			case <-time.After(14 * time.Second):
				return events, &IngestError{Status: http.StatusServiceUnavailable}
			}
		}, make([]spool.Event, 200), true, 0, time.Now())
		if end, _ := ctx.Deadline(); time.Until(end) < 15*time.Second || len(out.undone) != 200 || out.err == nil {
			t.Errorf("%s left, %d kept (%v), want a whole request and all", time.Until(end), len(out.undone), out.err)
		}
	})
}

func TestEventsSetAsideLeaveTimeForOtherProjects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		aside := spool.Event{Time: time.Now(), RefusedAt: time.Now()}
		events := []spool.Event{aside, aside, aside}
		out := shipBy(ctx, func(ctx context.Context, events []spool.Event) ([]spool.Event, error) {
			select {
			case <-ctx.Done():
				return events, ctx.Err()
			case <-time.After(13 * time.Second):
				return events, &IngestError{Status: http.StatusServiceUnavailable}
			}
		}, events, true, 0, time.Now())
		if end, _ := ctx.Deadline(); time.Until(end) < 14*time.Second || len(out.undone) != 3 {
			t.Errorf("%s left, %d kept, want 15 s and all", time.Until(end), len(out.undone))
		}
	})
}

func TestARefusedEventAboutToExpireDoesNotWait(t *testing.T) {
	now := time.Now()
	for age, want := range map[time.Duration]bool{time.Hour: true, spool.MaxAge - 3*time.Hour: true, spool.MaxAge - 20*time.Minute: false} {
		if got := setAside(spool.Event{EnqueuedAt: now.Add(-age), RefusedAt: now}, now); got != want {
			t.Errorf("aged %s: set aside %v, want %v", age, got, want)
		}
	}
}

func TestASplitStopsWhenTheServerKeySignInChanges(t *testing.T) {
	m, r, enr := signInMachine(t, sendas.NoPersonLane, &fakeSignIn{}, "p1")
	signIn := func(on bool) {
		if err := config.UpdateProfile(m.config, config.DefaultProfile, func(p *config.Profile) { p.SetServerKeySignIn(on, routedAuth); p.Project = "p1" }); err != nil {
			t.Error(err)
		}
	}
	signIn(true)
	if err := keystore.Set(m.config, "p1", testKey, keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if posts.Add(1) == 2 {
			signIn(false)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	for _, name := range eventNames(201) {
		e := eventFor(enr["p1"], name, "")
		e.NoPerson = true
		m.queueRaw(e)
	}
	cfg := &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, ServerKeyAuthURL: routedAuth, OTLPURL: srv.URL, ServerKeySignIn: true, Project: "p1"}
	for range 2 {
		r.Flush(t.Context(), m.spool, cfg, true, 0)
	}
	if n := posts.Load(); n != 2 || m.pending() != 201 {
		t.Errorf("%d requests, %d pending; want none after the sign-in changed", n, m.pending())
	}
}

func TestASearchCutShortStillReportsTheRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := shipBy(t.Context(), func(_ context.Context, events []spool.Event) ([]spool.Event, error) {
			if len(events) == 2 {
				return events, &IngestError{Status: http.StatusBadRequest}
			}
			time.Sleep(searchTime + time.Second)
			return events, nil
		}, make([]spool.Event, 2), true, 0, time.Now())
		if out.accepted != 1 || len(out.undone) != 1 || out.refusal == nil {
			t.Errorf("%d accepted, %d kept, refusal %v; want 1, 1 and the first answer", out.accepted, len(out.undone), out.refusal)
		}
	})
}

func TestASignInChangeDuringASplitStopsTheNextBatchToo(t *testing.T) {
	t.Run("signed out", func(t *testing.T) {
		nextBatchStops(t, func(p *config.Profile) { p.SetServerKeySignIn(false, routedAuth) })
	})
	t.Run("another project", func(t *testing.T) {
		nextBatchStops(t, func(p *config.Profile) { p.Project = "p2"; p.ServerKeyGeneration++ })
	})
}

func TestAServerKeyReplacedDuringASplitStopsTheNextBatchToo(t *testing.T) {
	nextBatchStops(t, nil)
}

func nextBatchStops(t *testing.T, change func(*config.Profile)) {
	t.Helper()
	m, r, enr := signInMachine(t, sendas.NoPersonLane, &fakeSignIn{}, "p1")
	update := func(change func(*config.Profile)) {
		if err := config.UpdateProfile(m.config, config.DefaultProfile, change); err != nil {
			t.Error(err)
		}
	}
	update(func(p *config.Profile) { p.SetServerKeySignIn(true, routedAuth); p.Project = "p1" })
	if err := keystore.Set(m.config, "p1", testKey, keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch posts.Add(1) {
		case 1, 2:
			w.WriteHeader(http.StatusInternalServerError)
		case 4:
			if change != nil {
				update(change)
			} else if err := keystore.Set(m.config, "p1", testKey+"2", keystore.Hosts{}); err != nil {
				t.Error(err)
			}
		}
	}))
	t.Cleanup(srv.Close)
	for _, name := range eventNames(201) {
		e := eventFor(enr["p1"], name, "")
		e.NoPerson = true
		m.queueRaw(e)
	}
	cfg := &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, ServerKeyAuthURL: routedAuth, OTLPURL: srv.URL, ServerKeySignIn: true, Project: "p1"}
	for range 2 {
		r.Flush(t.Context(), m.spool, cfg, true, 0)
	}
	if n := posts.Load(); n != 4 || m.pending() != 1 {
		t.Errorf("%d requests, %d pending; want the last event kept after the sign-in changed", n, m.pending())
	}
}

func TestASignOutStopsTheHourlyTriesToo(t *testing.T) {
	m, r, enr := signInMachine(t, sendas.NoPersonLane, &fakeSignIn{}, "p1")
	signIn := func(on bool) {
		if err := config.UpdateProfile(m.config, config.DefaultProfile, func(p *config.Profile) { p.SetServerKeySignIn(on, routedAuth); p.Project = "p1" }); err != nil {
			t.Error(err)
		}
	}
	signIn(true)
	if err := keystore.Set(m.config, "p1", testKey, keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		posts.Add(1)
		signIn(false)
	}))
	t.Cleanup(srv.Close)
	for _, name := range eventNames(2) {
		e := eventFor(enr["p1"], name, "")
		e.NoPerson, e.RefusedAt = true, time.Now().Add(-2*time.Hour)
		m.queueRaw(e)
	}
	cfg := &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, ServerKeyAuthURL: routedAuth, OTLPURL: srv.URL, ServerKeySignIn: true, Project: "p1"}
	r.Flush(t.Context(), m.spool, cfg, true, 0)
	if n := posts.Load(); n != 1 || m.pending() != 1 {
		t.Errorf("%d requests, %d pending; want the second event kept after the sign-out", n, m.pending())
	}
}

func TestAnEventRateLimitedOnItsHourlyTryRejoinsTheOthers(t *testing.T) {
	var requests [][]string
	answer := func(limit int) sendFunc {
		return func(_ context.Context, events []spool.Event) ([]spool.Event, error) {
			var ids []string
			for _, e := range events {
				ids = append(ids, e.Name)
			}
			requests = append(requests, ids)
			if len(requests) > limit {
				return events, &IngestError{Status: http.StatusTooManyRequests, RetryLater: true}
			}
			return events, nil
		}
	}
	old, now := spool.Event{Name: "old", Time: time.Now(), RefusedAt: time.Now().Add(-2 * time.Hour)}, time.Now()
	out := shipBy(t.Context(), answer(1), []spool.Event{old, {Name: "new-1"}}, false, 0, now)
	if len(out.undone) != 1 || out.undone[0].Name != "old" {
		t.Fatalf("%+v kept, want the old event", out.undone)
	}
	requests = nil
	out = shipBy(t.Context(), answer(1), append(out.undone, spool.Event{Name: "new-2"}), true, 0, now.Add(time.Hour))
	if len(out.undone) != 0 || len(requests) != 1 {
		t.Errorf("%d requests, %d kept; want the old event sent with the new one", len(requests), len(out.undone))
	}
}

func TestALoneRefusedEventGetsAWholeRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
		defer cancel()
		out := shipBy(ctx, func(ctx context.Context, events []spool.Event) ([]spool.Event, error) {
			select {
			case <-ctx.Done():
				return events, ctx.Err()
			case <-time.After(14500 * time.Millisecond):
				return events, nil
			}
		}, []spool.Event{{Time: time.Now(), RefusedAt: time.Now().Add(-2 * time.Hour)}}, false, 0, time.Now())
		if out.accepted != 1 {
			t.Errorf("not accepted in 14.5 s: %v", out.err)
		}
	})
}

func TestAServerKeyReplacedDuringASplitStopsIt(t *testing.T) {
	m, r, enr := signInMachine(t, sendas.NoPersonLane, &fakeSignIn{}, "p1")
	if err := config.UpdateProfile(m.config, config.DefaultProfile, func(p *config.Profile) { p.SetServerKeySignIn(true, routedAuth); p.Project = "p1" }); err != nil {
		t.Fatal(err)
	}
	if err := keystore.Set(m.config, "p1", testKey, keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if posts.Add(1) == 2 {
			if err := keystore.Set(m.config, "p1", testKey+"2", keystore.Hosts{}); err != nil {
				t.Error(err)
			}
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	for _, name := range eventNames(8) {
		e := eventFor(enr["p1"], name, "")
		e.NoPerson = true
		m.queueRaw(e)
	}
	cfg := &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, ServerKeyAuthURL: routedAuth, OTLPURL: srv.URL, ServerKeySignIn: true, Project: "p1"}
	for range 2 {
		r.Flush(t.Context(), m.spool, cfg, true, 0)
	}
	if n := posts.Load(); n != 2 || m.pending() != 8 {
		t.Errorf("%d requests, %d pending; want none with the old key", n, m.pending())
	}
}

func TestAnEventThatRunsOutOfTimeRejoinsTheOthers(t *testing.T) {
	for _, answer := range []time.Duration{10 * time.Second, 14 * time.Second} {
		t.Run(answer.String(), func(t *testing.T) { rejoins(t, answer) })
	}
}

func rejoins(t *testing.T, answer time.Duration) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		slow := func(ctx context.Context, events []spool.Event) ([]spool.Event, error) {
			select {
			case <-ctx.Done():
				return events, ctx.Err()
			case <-time.After(answer):
				return events, nil
			}
		}
		left := []spool.Event{{Name: "old", Time: time.Now(), RefusedAt: time.Now().Add(-2 * time.Hour)}}
		for range 2 {
			ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
			left = shipBy(ctx, slow, append(left, spool.Event{Name: "new"}), false, 0, time.Now()).undone
			cancel()
		}
		if len(left) != 0 {
			t.Errorf("%+v kept after two passes, want none", left)
		}
	})
}

func TestRefusedEventsAboutToExpireGoTogether(t *testing.T) {
	now := time.Now()
	events := make([]spool.Event, 17)
	for i := range events {
		events[i] = spool.Event{EnqueuedAt: now.Add(time.Minute - spool.MaxAge), RefusedAt: now.Add(-2 * time.Hour)}
	}
	requests := 0
	out := shipBy(t.Context(), func(_ context.Context, events []spool.Event) ([]spool.Event, error) {
		requests++
		return events, nil
	}, events, false, 0, now)
	if out.accepted != 17 || requests != 1 {
		t.Errorf("%d of 17 accepted in %d requests, want all in one", out.accepted, requests)
	}
	soon := spool.Event{EnqueuedAt: now.Add(5*time.Minute - spool.MaxAge), RefusedAt: now.Add(4*time.Minute - refusedRetry)}
	if setAside(soon, now) {
		t.Error("an event with five minutes left still waits for its hourly try")
	}
}

func TestATimeoutAnswerSaysNothingAboutAnEvent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusRequestTimeout) }))
	t.Cleanup(srv.Close)
	_, err := (&otlpSender{Endpoint: srv.URL, APIKey: "k", HTTP: srv.Client()}).Send(t.Context(), []spool.Event{{Name: "a", Time: time.Now()}})
	if ingest, ok := errors.AsType[*IngestError](err); !ok || ingest.Status != http.StatusRequestTimeout || refusedContent(err) {
		t.Errorf("408 counts against the event, or did not arrive: %v", err)
	}
}

func shipBy(ctx context.Context, send sendFunc, all []spool.Event, failedBefore bool, spent int, now time.Time) shipped {
	end, _ := ctx.Deadline()
	return ship(ctx, end, send, all, failedBefore, spent, now)
}

func TestARefusedEventIsRetriedBesideManyProjects(t *testing.T) {
	m := newRoutedMachine(t)
	var projects []routing.Project
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		projects = append(projects, orgProject("org-"+n, "p"+n, "github.com/acme/r"+n))
	}
	enr := m.createState(config.DefaultProfile, aliceLane, projects, nil)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { posts.Add(1) }))
	t.Cleanup(srv.Close)
	for _, project := range projects {
		e := eventFor(enr[project.ProjectID], "ev", aliceLane)
		e.Repository = config.Repository{Origin: project.Policy.Repositories[0]}
		e.RefusedAt = time.Now().Add(-2 * time.Hour)
		m.queueRaw(e)
	}
	r := m.router(&fakeSignIn{account: aliceLane, token: "t"})
	r.OTLPPinned = true
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	r.Flush(ctx, m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
	if posts.Load() != 5 || m.pending() != 0 {
		t.Errorf("%d requests, %d pending; want all five projects sent", posts.Load(), m.pending())
	}
}

func TestConsentWithdrawnWhileAnotherProjectIsSentCoversTheNext(t *testing.T) {
	m := newRoutedMachine(t)
	projects := []routing.Project{orgProject("org-1", "p1", "github.com/acme/r1"), orgProject("org-2", "p2", "github.com/acme/r2")}
	enr := m.createState(config.DefaultProfile, aliceLane, projects, nil)
	var consented atomic.Bool
	consented.Store(true)
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		consented.Store(false)
	}))
	t.Cleanup(srv.Close)
	for _, project := range projects {
		e := routedEvent(aliceLane, config.DefaultProfile, enr[project.ProjectID], project.Policy.Repositories[0], semconv.TermaToolCallEvent)
		e.Attrs[semconv.GenAIMainAgentNameKey] = "codex"
		e.Attrs[semconv.GenAIToolCallArgumentsKey] = "PRIVATE"
		m.queueRaw(e)
	}
	r := m.router(&fakeSignIn{account: aliceLane, token: "t"})
	r.OTLPPinned, r.maxConcurrency = true, 1
	r.Consent = func(string, hookrun.Consent) bool { return consented.Load() }
	r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
	if len(bodies) != 2 || !strings.Contains(bodies[0], "PRIVATE") || strings.Contains(bodies[1], "PRIVATE") {
		t.Errorf("%d requests; want two, and the content only in the one before consent was withdrawn", len(bodies))
	}
}
