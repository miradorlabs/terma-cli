package history

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func TestClassifyHTTPResponse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		status         int
		reason         string
		historical     bool
		canRefresh     bool
		consecutive401 bool
		want           retryAction
	}{
		{"200 inspects partial success", 200, "", true, true, false, actionInspectSuccess},
		{"204 inspects partial success", 204, "", false, false, false, actionInspectSuccess},
		{"404 historical falls back", 404, "", true, true, false, actionFallbackLegacy},
		{"404 legacy is a route error", 404, "", false, true, false, actionExistingError},
		{"401 first refreshes", 401, "", true, true, false, actionRefreshAuth},
		{"401 consecutive stops", 401, "", true, true, true, actionExistingError},
		{"401 without user sign-in stops", 401, "", true, false, false, actionExistingError},
		{"401 SIGN_IN_RETIRED never refreshes", 401, sendas.ReasonSignInRetired, true, true, false, actionExistingError},
		{"401 ORG_NOT_ACCESSIBLE never refreshes", 401, reasonOrgNotAccessible, true, true, false, actionExistingError},
		{"403 ORG_NOT_ACCESSIBLE", 403, reasonOrgNotAccessible, true, true, false, actionExistingError},
		{"403", 403, "", true, true, false, actionExistingError},
		{"405", 405, "", true, true, false, actionExistingError},
		{"400", 400, "", true, true, false, actionExistingError},
		{"413", 413, "", true, true, false, actionExistingError},
		{"429", 429, "", true, true, false, actionRetryThrottle},
		{"503", 503, "", true, true, false, actionRetryThrottle},
		{"408", 408, "", true, true, false, actionRetryNetwork},
		{"500", 500, "", true, true, false, actionRetryNetwork},
		{"501", 501, "", true, true, false, actionRetryNetwork},
		{"502", 502, "", true, true, false, actionRetryNetwork},
		{"504", 504, "", true, true, false, actionRetryNetwork},
		{"507", 507, "", true, true, false, actionRetryNetwork},
		{"520", 520, "", true, true, false, actionRetryNetwork},
		{"521", 521, "", true, true, false, actionRetryNetwork},
		{"522", 522, "", true, true, false, actionRetryNetwork},
		{"523", 523, "", true, true, false, actionRetryNetwork},
		{"524", 524, "", true, true, false, actionRetryNetwork},
		{"503 SIGN_IN_RETIRED", 503, sendas.ReasonSignInRetired, true, true, false, actionExistingError},
	}
	for _, tc := range cases {
		if got := classifyHTTPResponse(tc.status, tc.reason, tc.historical, tc.canRefresh, tc.consecutive401); got != tc.want {
			t.Errorf("%s: classifyHTTPResponse = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestLegacyPathMapsOnlyHistoricalPaths(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/v1/historical/logs":   "/v1/logs",
		"/v1/historical/traces": "/v1/traces",
		"/v1/logs":              "/v1/logs",
		"/v1/other":             "/v1/other",
	} {
		if got := legacyPath(in); got != want {
			t.Errorf("legacyPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPositiveJitterNeverShortensTheServerWait(t *testing.T) {
	t.Parallel()
	base := 7 * time.Second
	for _, r := range []float64{-1, 0, 0.25, 0.5, 0.999, 1, 2} {
		got := positiveJitter(base, 25, func() float64 { return r })
		if got < base || got > base+base/4 {
			t.Errorf("positiveJitter(7s, rand=%v) = %v, want within [7s, 8.75s]", r, got)
		}
	}
	if got := positiveJitter(0, 25, func() float64 { return 1 }); got != 0 {
		t.Errorf("positiveJitter(0) = %v, want 0", got)
	}
}

func TestThrottleTrackerBacksOffAndKeepsItsOwnBudget(t *testing.T) {
	t.Parallel()
	tt := newThrottleTracker(func() float64 { return 0 })
	var waits []time.Duration
	for range 8 {
		w, ok := tt.next(0)
		if !ok {
			t.Fatalf("fallback wait %v did not fit the budget", w)
		}
		waits = append(waits, w)
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 2 * time.Minute, 2 * time.Minute, 2 * time.Minute}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("fallback waits = %v, want %v", waits, want)
		}
	}

	tt = newThrottleTracker(func() float64 { return 1 })
	w, ok := tt.next(10 * time.Minute)
	if !ok || w != 12*time.Minute+30*time.Second {
		t.Fatalf("Retry-After 10m with full jitter = %v ok=%v, want 12m30s", w, ok)
	}

	tt = newThrottleTracker(func() float64 { return 0 })
	for i := range 3 {
		if w, ok := tt.next(10 * time.Minute); !ok || w != 10*time.Minute {
			t.Fatalf("wait %d = %v ok=%v, want 10m within budget", i, w, ok)
		}
	}
	if w, ok := tt.next(time.Second); ok {
		t.Fatalf("wait past the 30m budget = %v ok=true, want refused", w)
	}

	tt = newThrottleTracker(func() float64 { return 0 })
	if w, ok := tt.next(31 * time.Minute); ok || w != 31*time.Minute {
		t.Fatalf("Retry-After 31m = %v ok=%v, want refused without shortening", w, ok)
	}
}

type fakeKeepaliveClock struct {
	mu      sync.Mutex
	cond    *sync.Cond
	now     time.Time
	pending map[int]fakeTimer
	nextID  int
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newFakeKeepaliveClock() *fakeKeepaliveClock {
	c := &fakeKeepaliveClock{now: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), pending: map[int]fakeTimer{}}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *fakeKeepaliveClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeKeepaliveClock) After(d time.Duration) (<-chan time.Time, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch, func() {}
	}
	id := c.nextID
	c.nextID++
	c.pending[id] = fakeTimer{at: c.now.Add(d), ch: ch}
	c.cond.Broadcast()
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.pending, id)
	}
}

func (c *fakeKeepaliveClock) waitArmed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.pending) == 0 {
		c.cond.Wait()
	}
}

func (c *fakeKeepaliveClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	target := c.now.Add(d)
	for {
		id, due := -1, fakeTimer{}
		for i, tm := range c.pending {
			if !tm.at.After(target) && (id < 0 || tm.at.Before(due.at)) {
				id, due = i, tm
			}
		}
		if id < 0 {
			c.now = target
			return
		}
		delete(c.pending, id)
		c.now = due.at
		due.ch <- due.at
		for len(c.pending) == 0 {
			c.cond.Wait()
		}
	}
}

func (c *fakeKeepaliveClock) Sleep(_ context.Context, d time.Duration) error {
	c.Advance(d)
	return nil
}

type keepaliveLog struct {
	mu     sync.Mutex
	clock  *fakeKeepaliveClock
	events []RetryWaitEvent
	at     []time.Time
}

func (l *keepaliveLog) emit(ev RetryWaitEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, ev)
	l.at = append(l.at, l.clock.Now())
}

func newFakeKeepalive(clock *fakeKeepaliveClock) (*Keepalive, *keepaliveLog) {
	log := &keepaliveLog{clock: clock}
	return newKeepalive(log.emit, keepaliveInterval, clock.Now, clock.After), log
}

func TestKeepaliveFiresDuringASlowCallAndJoinsBeforeReturning(t *testing.T) {
	t.Parallel()
	clock := newFakeKeepaliveClock()
	k, log := newFakeKeepalive(clock)
	k.runInFlight(context.Background(), RetryPhaseHoldings, func() {
		clock.waitArmed()
		clock.Advance(65 * time.Second)
	})
	if len(log.events) != 2 {
		t.Fatalf("keepalives during a 65s call = %d, want 2 (%v)", len(log.events), log.events)
	}
	for i, ev := range log.events {
		if ev.Phase != RetryPhaseHoldings || ev.Status != 0 || ev.Elapsed != time.Duration(i+1)*30*time.Second {
			t.Errorf("keepalive %d = %+v, want holdings at %ds", i, ev, (i+1)*30)
		}
	}
}

func TestKeepaliveClockSpansShortCallsAndWaits(t *testing.T) {
	t.Parallel()
	clock := newFakeKeepaliveClock()
	start := clock.Now()
	k, log := newFakeKeepalive(clock)
	for range 3 {
		k.runInFlight(context.Background(), RetryPhaseUpload, func() {
			clock.waitArmed()
			clock.Advance(20 * time.Second)
		})
		if err := k.sleep(context.Background(), 15*time.Second, RetryPhaseUpload, http.StatusTooManyRequests, clock.Sleep); err != nil {
			t.Fatal(err)
		}
	}
	end := clock.Now()
	if end.Sub(start) != 105*time.Second {
		t.Fatalf("simulated run = %v, want 105s", end.Sub(start))
	}
	marks := append(append([]time.Time{start}, log.at...), end)
	for i := 1; i < len(marks); i++ {
		if gap := marks[i].Sub(marks[i-1]); gap > keepaliveInterval {
			t.Fatalf("silence of %v between lines (keepalives at %v)", gap, log.at)
		}
	}
	if len(log.events) != 3 {
		t.Fatalf("keepalives over 105s = %d, want 3 at 30s, 60s and 90s (%v)", len(log.events), log.at)
	}
	if ev := log.events[0]; ev.Status != http.StatusTooManyRequests || ev.Wait != 15*time.Second || ev.Elapsed != 10*time.Second {
		t.Errorf("first keepalive = %+v, want a 429 wait of 15s at 10s", ev)
	}
}

func TestKeepaliveMarkPushesTheNextTickBack(t *testing.T) {
	t.Parallel()
	clock := newFakeKeepaliveClock()
	k, log := newFakeKeepalive(clock)
	clock.Advance(25 * time.Second)
	k.Mark()
	if err := k.sleep(context.Background(), 29*time.Second, RetryPhaseUpload, http.StatusServiceUnavailable, clock.Sleep); err != nil {
		t.Fatal(err)
	}
	if len(log.events) != 0 {
		t.Fatalf("keepalives within 30s of the last line = %v, want none", log.events)
	}
}

func TestKeepaliveSleepStopsOnCancel(t *testing.T) {
	t.Parallel()
	clock := newFakeKeepaliveClock()
	k, _ := newFakeKeepalive(clock)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := k.sleep(ctx, time.Minute, RetryPhaseUpload, 429, func(ctx context.Context, d time.Duration) error { return ctx.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("sleep after cancel = %v, want context.Canceled", err)
	}
}

func TestNilKeepaliveRunsAndSleepsPlainly(t *testing.T) {
	t.Parallel()
	var k *Keepalive
	ran := false
	k.runInFlight(context.Background(), RetryPhaseUpload, func() { ran = true })
	var slept time.Duration
	_ = k.sleep(context.Background(), 45*time.Second, RetryPhaseUpload, 429, func(_ context.Context, d time.Duration) error {
		slept += d
		return nil
	})
	k.Mark()
	if !ran || slept != 45*time.Second {
		t.Fatalf("nil keepalive ran=%v slept=%v, want true 45s", ran, slept)
	}
	if NewKeepalive(nil, 0) != nil {
		t.Fatal("NewKeepalive(nil) should be nil so callers without progress pay nothing")
	}
}
