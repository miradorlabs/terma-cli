package history

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestOfflineBudgetAlsoBoundsFastIngestRetries(t *testing.T) {
	for _, limit := range []time.Duration{0, time.Second, 5 * time.Second, 2 * time.Minute} {
		t.Run(limit.String(), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusNetworkAuthenticationRequired)
			}))
			defer srv.Close()
			clock := newFakeWireClock()
			tr := &Transport{HTTP: srv.Client(), BytesPerSec: 1 << 30, OfflineWait: limit, OfflineWaitSet: true, Now: clock.Now, Sleep: clock.Sleep, Rand: func() float64 { return 1 }}
			err := tr.NewRoutePacer().Send(t.Context(), SendRequest{Endpoint: srv.URL, ServerKey: "test", Body: []byte("x")})
			waits := clock.take()
			if failure, ok := errors.AsType[*TransientError](err); !ok || failure.strike || sumDurations(waits) != limit || int(calls.Load()) != len(waits)+1 {
				t.Fatalf("err=%v attempts=%d sleeps=%v, want total %v", err, calls.Load(), waits, limit)
			}
		})
	}
}

func TestOfflineRecoveryPreservesServerRetriesAndResetsOfflineBackoff(t *testing.T) {
	var requests atomic.Int32
	statuses := []int{511, 511, 511, 511, 511, 502, 511, 502, 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(statuses[min(int(requests.Add(1)-1), len(statuses)-1)])
	}))
	defer srv.Close()
	clock := newFakeWireClock()
	tr := &Transport{HTTP: srv.Client(), BytesPerSec: 1 << 30, OfflineWait: time.Minute, Now: clock.Now, Sleep: clock.Sleep, Rand: func() float64 { return 0 }}
	err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ServerKey: "test", Body: []byte("x")})
	want := []time.Duration{1, 2, 4, 8, 16, 1, 1, 2}
	for i := range want {
		want[i] *= time.Second
	}
	if waits := clock.take(); err != nil || !slices.Equal(waits, want) || requests.Load() != int32(len(statuses)) {
		t.Errorf("err=%v requests=%d sleeps=%v, want %v", err, requests.Load(), waits, want)
	}
}

func TestOfflineBudgetIncludesFailedRequestTime(t *testing.T) {
	for _, phase := range []string{RetryPhaseHoldings, RetryPhaseUpload} {
		t.Run(phase, func(t *testing.T) {
			clock := newFakeWireClock()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				clock.mu.Lock()
				clock.now = clock.now.Add(1400 * time.Millisecond)
				clock.mu.Unlock()
				w.WriteHeader(http.StatusNetworkAuthenticationRequired)
			}))
			defer srv.Close()
			var err error
			if phase == RetryPhaseHoldings {
				c := batchChecker(srv)
				c.OfflineWait, c.Now, c.Sleep = time.Second, clock.Now, clock.Sleep
				_, err = c.Check(t.Context(), routing.Project{ProjectID: "p1"}, []string{"s1"})
			} else {
				tr := &Transport{HTTP: srv.Client(), OfflineWait: time.Second, Now: clock.Now, Sleep: clock.Sleep}
				err = tr.NewRoutePacer().Send(t.Context(), SendRequest{Endpoint: srv.URL, ServerKey: "test", Body: []byte("x")})
			}
			if waits := clock.take(); err == nil || calls.Load() != 1 || len(waits) != 0 {
				t.Fatalf("err=%v attempts=%d sleeps=%v, slow request exhausted the budget", err, calls.Load(), waits)
			}
		})
	}
}

type testRetryScheduler struct {
	deferrals int
	wait      time.Duration
	gate      *pauseGate
	clock     *fakeWireClock
	gated     bool
}

func (r *testRetryScheduler) OfflineDeferrals() int { return r.deferrals }
func (r *testRetryScheduler) Recovered()            { r.deferrals = 0 }

func (r *testRetryScheduler) DeferRetry(state string, wait time.Duration) error {
	r.wait = wait
	if state == PauseStateOffline {
		r.deferrals++
	}
	if r.gate != nil {
		r.gated = r.gate.remaining(instantOf(r.clock.Now())) == wait
	}
	return context.Canceled
}

func TestSustainedOfflineWorkersResumeBackoffUntilRecovery(t *testing.T) {
	for _, phase := range []string{RetryPhaseHoldings, RetryPhaseUpload} {
		t.Run(phase, func(t *testing.T) {
			clock := newFakeWireClock()
			var calls atomic.Int32
			var status atomic.Int32
			status.Store(511)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(int(status.Load()))
			}))
			defer srv.Close()
			r := &testRetryScheduler{clock: clock}
			makeRequest := func() error {
				calls.Store(0)
				r.wait, r.gated = 0, false
				if phase == RetryPhaseHoldings {
					c := batchChecker(srv)
					c.Retry, c.InfiniteOffline, c.Now, c.Sleep = r, true, clock.Now, clock.Sleep
					_, err := c.Check(t.Context(), routing.Project{ProjectID: "p1"}, []string{"s1"})
					return err
				}
				tr := &Transport{HTTP: srv.Client(), InfiniteOffline: true, Retry: r, Now: clock.Now, Sleep: clock.Sleep, Rand: func() float64 { return 0 }}
				p := tr.NewRoutePacer()
				r.gate = &p.gate
				return p.Send(t.Context(), SendRequest{Endpoint: srv.URL, ServerKey: "test", Body: []byte("x")})
			}
			for i, sec := range []int{15, 30, 60, 120, 240, 300, 300} {
				err := makeRequest()
				if waits := clock.take(); !errors.Is(err, context.Canceled) || r.wait != time.Duration(sec)*time.Second ||
					i == 0 && len(waits) == 0 || i > 0 && (len(waits) != 0 || calls.Load() != 1) || phase == RetryPhaseUpload && !r.gated {
					t.Fatalf("pass=%d err=%v wait=%v calls=%d sleeps=%v gated=%t", i, err, r.wait, calls.Load(), waits, r.gated)
				}
			}
			status.Store(429)
			if err := makeRequest(); !errors.Is(err, context.Canceled) || r.wait != 7*time.Second || r.deferrals != 0 {
				t.Fatalf("server delay should reset the outage: err=%v wait=%v deferrals=%d", err, r.wait, r.deferrals)
			}
			status.Store(511)
			if err := makeRequest(); !errors.Is(err, context.Canceled) || r.wait != 15*time.Second || calls.Load() < 2 {
				t.Fatalf("new outage lost fast retries: err=%v wait=%v calls=%d", err, r.wait, calls.Load())
			}
		})
	}
}
