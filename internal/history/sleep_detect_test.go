package history

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
)

type scriptedWakeClock struct {
	mu     sync.Mutex
	cur    instant
	steps  []func(instant, time.Duration) instant
	slices []time.Duration
}

func (c *scriptedWakeClock) clock() wakeClock {
	return wakeClock{
		read: func() instant {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.cur
		},
		after: func(d time.Duration) (<-chan time.Time, func()) {
			c.mu.Lock()
			c.slices = append(c.slices, d)
			step := func(i instant, d time.Duration) instant { return i.add(d) }
			if len(c.steps) > 0 {
				step, c.steps = c.steps[0], c.steps[1:]
			}
			c.cur = step(c.cur, d)
			c.mu.Unlock()
			ch := make(chan time.Time, 1)
			ch <- time.Time{}
			return ch, func() {}
		},
	}
}

func baseInstant() instant {
	return instant{wall: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), mono: time.Hour}
}

func TestSleepWallMonoEndsAtOnceAfterALidSleep(t *testing.T) {
	t.Parallel()
	c := &scriptedWakeClock{cur: baseInstant(), steps: []func(instant, time.Duration) instant{
		func(i instant, d time.Duration) instant {
			return instant{wall: i.wall.Add(8 * time.Hour), mono: i.mono + d}
		},
	}}
	var wakes int
	if err := sleepWallMono(context.Background(), 10*time.Minute, c.clock(), func() { wakes++ }); err != nil {
		t.Fatal(err)
	}
	if len(c.slices) != 1 || c.slices[0] != sleepSliceMax || wakes != 1 {
		t.Fatalf("slices = %v wakes = %d, want one 15s slice then an immediate return with one wake", c.slices, wakes)
	}
}

func TestSleepWallMonoStaysBoundedWhenTheWallClockStepsBack(t *testing.T) {
	t.Parallel()
	back := func(i instant, d time.Duration) instant {
		return instant{wall: i.wall.Add(-time.Hour), mono: i.mono + d}
	}
	c := &scriptedWakeClock{cur: baseInstant(), steps: []func(instant, time.Duration) instant{back, back, back, back}}
	var wakes int
	if err := sleepWallMono(context.Background(), time.Minute, c.clock(), func() { wakes++ }); err != nil {
		t.Fatal(err)
	}
	if got := sumDurations(c.slices); got != time.Minute || wakes != 0 {
		t.Fatalf("slept %v in %v with %d wakes, want exactly the 1m monotonic budget and no wake", got, c.slices, wakes)
	}
}

func TestSleepWallMonoHonorsCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	clk := wakeClock{read: baseInstant, after: func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} }}
	if err := sleepWallMono(ctx, time.Hour, clk, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestWakeNotifierDeduplicatesConcurrentWakers(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	w := &wakeNotifier{fn: func() { calls.Add(1) }}
	now := baseInstant()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { w.fire(now) })
	}
	wg.Wait()
	w.fire(now.add(time.Second))
	w.fire(now.add(wakeCooldown + time.Second))
	if calls.Load() != 2 {
		t.Fatalf("wake handler ran %d times, want 2 (8 concurrent wakers collapse, a later wake past the cooldown runs again)", calls.Load())
	}
}

func TestGateAndPaceDeadlinesUseTheEarlierOfWallAndMonotonic(t *testing.T) {
	t.Parallel()
	var cur instant
	var mu sync.Mutex
	read := func() instant {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	set := func(i instant) {
		mu.Lock()
		cur = i
		mu.Unlock()
	}
	set(baseInstant())
	tr := &Transport{BytesPerSec: 1 << 20, Now: func() time.Time { return read().wall }, mono: func() time.Duration { return read().mono }}
	p := tr.NewRoutePacer()
	start := read()
	p.gate.holdAt(start.add(10 * time.Minute))
	p.reserve(600<<20, 0)

	set(instant{wall: start.wall.Add(8 * time.Hour), mono: start.mono + time.Second})
	if rem := p.gate.remaining(tr.instant()); rem > 0 {
		t.Fatalf("gate remaining after an 8h lid sleep = %v, want cleared", rem)
	}
	if wait, s := p.reserve(1, 0); wait != 0 || s.gated {
		t.Fatalf("pace wait after an 8h lid sleep = %v gated = %v, want 0 and not gated", wait, s.gated)
	}

	q := tr.NewRoutePacer()
	set(start)
	q.gate.holdAt(start.add(10 * time.Minute))
	set(instant{wall: start.wall.Add(-time.Hour), mono: start.mono + time.Minute})
	if rem := q.gate.remaining(tr.instant()); rem != 9*time.Minute {
		t.Fatalf("gate remaining after the wall clock stepped back 1h = %v, want the monotonic 9m", rem)
	}
}

func TestKeepaliveSleepIsBoundedByTheWallClock(t *testing.T) {
	t.Parallel()
	wall := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return wall
	}
	k := newKeepalive(func(RetryWaitEvent) {}, 30*time.Second, now, realAfter)
	var slept []time.Duration
	err := k.sleep(context.Background(), 10*time.Minute, RetryPhaseUpload, 429, func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		mu.Lock()
		wall = wall.Add(8 * time.Hour)
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(slept) != 1 || slept[0] != 30*time.Second {
		t.Fatalf("slices = %v, want one 30s slice then a return once the wall clock passed the deadline", slept)
	}
	if k.ActiveWaits() != 0 {
		t.Fatalf("active waits = %d after the sleep returned, want 0", k.ActiveWaits())
	}
}

func TestHeartbeatSkipsTicksWhileAnExplicitWaitIsActive(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var events []RetryWaitEvent
	k := newKeepalive(func(ev RetryWaitEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, 20*time.Millisecond, time.Now, realAfter)
	stop := k.StartHeartbeat(context.Background(), func() string { return RetryPhaseDiscover })
	_ = k.sleep(context.Background(), 120*time.Millisecond, RetryPhaseUpload, 429, sleepContext)
	time.Sleep(60 * time.Millisecond)
	stop()
	mu.Lock()
	defer mu.Unlock()
	var throttled, idle int
	for _, ev := range events {
		switch {
		case ev.Status == 429:
			throttled++
		case ev.Phase == RetryPhaseDiscover && ev.Status == 0:
			idle++
		}
	}
	if throttled == 0 || idle == 0 {
		t.Fatalf("events = %+v, want 429 ticks during the wait and idle discover ticks after it", events)
	}
	for i, ev := range events {
		if ev.Status == 0 && i > 0 && events[i-1].Status == 429 && ev.Elapsed < 100*time.Millisecond {
			t.Fatalf("an idle tick %+v interleaved with the explicit 429 wait", ev)
		}
	}
}

func TestCredentialRetryableOnlyForNetworkAndServerErrors(t *testing.T) {
	t.Parallel()
	opErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"dial error", fmt.Errorf("refresh: %w", opErr), true},
		{"dns error", &net.DNSError{Err: "no such host", Name: "auth.example.test"}, true},
		{"unexpected eof", fmt.Errorf("token: %w", io.ErrUnexpectedEOF), true},
		{"server 503", &api.Error{StatusCode: 503}, true},
		{"captive portal", fmt.Errorf("refresh: %w", api.ErrCaptivePortal), true},
		{"sign-in temporarily unavailable", fmt.Errorf("refresh: %w", api.ErrSignInUnavailable), true},
		{"captive portal redirect", &url.Error{Op: "Post", URL: "https://auth.example.test/token", Err: api.ErrRedirectRefused}, true},
		{"refresh request timed out", &url.Error{Op: "Post", URL: "https://auth.example.test/token", Err: context.DeadlineExceeded}, true},
		{"refresh deadline", fmt.Errorf("redeem: %w", context.DeadlineExceeded), true},
		{"sign-in lost wrapping a timeout", &SignInLostError{Err: context.DeadlineExceeded}, false},
		{"server 400", &api.Error{StatusCode: 400}, false},
		{"block page 451", &api.Error{StatusCode: 451, WebPage: true}, true},
		{"not logged in", auth.ErrNotLoggedIn, false},
		{"sign-in retired", auth.ErrSignInRetired, false},
		{"tokens unreadable", auth.ErrTokensUnreadable, false},
		{"keychain locked", &secret.UnavailableError{}, false},
		{"canceled", context.Canceled, false},
		{"plain", errors.New("token store corrupt"), false},
		{"sign-in lost wrapping a network error", &SignInLostError{Err: opErr}, false},
		{"account changed", &AccountChangedError{Err: opErr}, false},
	} {
		if got := credentialRetryable(tc.err); got != tc.want {
			t.Errorf("%s: credentialRetryable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

type flakySignIn struct {
	fakeSignIn
	failures atomic.Int32
	err      error
	block    chan struct{}
	entered  chan struct{}
}

func (f *flakySignIn) Token(ctx context.Context, account string) (string, error) {
	if f.entered != nil {
		f.entered <- struct{}{}
		<-f.block
	}
	if f.failures.Add(-1) >= 0 {
		return "", f.err
	}
	return f.fakeSignIn.Token(ctx, account)
}

func TestACredentialNetworkErrorWaitsAndRerunsBeforeAttempt(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := drainServer(t, func(*http.Request, []byte) { posts.Add(1) })
	si := &flakySignIn{fakeSignIn: fakeSignIn{account: "a", tokens: []string{"t"}}, err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network is unreachable")}}
	si.failures.Store(2)
	clock := newFakeWireClock()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: si, BytesPerSec: 1 << 30, Now: clock.Now, Sleep: clock.Sleep, Rand: func() float64 { return 0 }}
	var checks int
	err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x"), FailOnSignInLost: true, BeforeAttempt: func(context.Context) error {
		checks++
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 || checks != 4 {
		t.Fatalf("posts = %d checks = %d, want 1 post and 4 checks (one per credential try plus the final pre-post check)", posts.Load(), checks)
	}
	if got := clock.take(); len(got) != 2 || got[0] != time.Second || got[1] != 2*time.Second {
		t.Fatalf("sleeps = %v, want [1s 2s] backoff between sign-in retries", got)
	}
}

func TestASignedOutCredentialIsNeverRetried(t *testing.T) {
	t.Parallel()
	srv := drainServer(t, nil)
	si := &flakySignIn{fakeSignIn: fakeSignIn{account: "a", tokens: []string{"t"}}, err: auth.ErrNotLoggedIn}
	si.failures.Store(5)
	clock := newFakeWireClock()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: si, Now: clock.Now, Sleep: clock.Sleep}
	err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x"), FailOnSignInLost: true})
	if _, ok := errors.AsType[*SignInLostError](err); !ok {
		t.Fatalf("err = %v, want SignInLostError", err)
	}
	if len(clock.take()) != 0 {
		t.Fatal("a signed-out credential must not wait and retry")
	}
}

func TestPolicyChangeDuringASlowSuccessfulRefreshStopsWithoutPacingDebt(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := drainServer(t, func(*http.Request, []byte) { posts.Add(1) })
	si := &flakySignIn{fakeSignIn: fakeSignIn{account: "a", tokens: []string{"t"}}, block: make(chan struct{}), entered: make(chan struct{}, 1)}
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: si, BytesPerSec: 1 << 30}
	var changed atomic.Bool
	var checks atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x"), BeforeAttempt: func(context.Context) error {
			checks.Add(1)
			if changed.Load() {
				return &preAttemptStopError{skipReason: SkipPolicyChanged, reason: "policy changed"}
			}
			return nil
		}})
	}()
	<-si.entered
	changed.Store(true)
	close(si.block)
	err := <-done
	if stop, ok := errors.AsType[*preAttemptStopError](err); !ok || stop.skipReason != SkipPolicyChanged {
		t.Fatalf("err = %v, want the policy change caught right before the post", err)
	}
	if posts.Load() != 0 || checks.Load() != 2 {
		t.Fatalf("posts = %d checks = %d, want 0 posts and 2 checks", posts.Load(), checks.Load())
	}
}

func TestPolicyChangeDuringALongPacingWaitStopsBeforeThePost(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := drainServer(t, func(*http.Request, []byte) { posts.Add(1) })
	var changed atomic.Bool
	clock := newFakeWireClock()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 10, Now: clock.Now, Sleep: func(ctx context.Context, d time.Duration) error {
		changed.Store(true)
		return clock.Sleep(ctx, d)
	}}
	p := tr.NewRoutePacer()
	p.reserve(1<<20, 0)
	err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x"), BeforeAttempt: func(context.Context) error {
		if changed.Load() {
			return &preAttemptStopError{skipReason: SkipPolicyChanged, reason: "policy changed"}
		}
		return nil
	}})
	if stop, ok := errors.AsType[*preAttemptStopError](err); !ok || stop.skipReason != SkipPolicyChanged || posts.Load() != 0 {
		t.Fatalf("err = %v posts = %d, want a policy stop and no post after the pacing wait", err, posts.Load())
	}
	if wait, _ := p.reserve(1, 0); wait > time.Second {
		t.Fatalf("pace slot left reserved after the stop: next wait %v", wait)
	}
}

func captiveServer(t *testing.T, bad int, respond func(http.ResponseWriter)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if n.Add(1) <= int32(bad) {
			respond(w)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestCaptivePortalResponsesWaitWithoutAStrike(t *testing.T) {
	t.Parallel()
	for name, respond := range map[string]func(http.ResponseWriter){
		"html 200": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<html>sign in to the hotel wifi</html>")
		},
		"511": func(w http.ResponseWriter) { w.WriteHeader(http.StatusNetworkAuthenticationRequired) },
		"redirect": func(w http.ResponseWriter) {
			w.Header().Set("Location", "http://portal.example.test/login")
			w.WriteHeader(http.StatusFound)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, n := captiveServer(t, 2, respond)
			client := srv.Client()
			client.CheckRedirect = NewHTTPClient().CheckRedirect
			clock := newFakeWireClock()
			tr := &Transport{Version: "test", HTTP: client, SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30, Now: clock.Now, Sleep: clock.Sleep}
			if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
				t.Fatal(err)
			}
			if n.Load() != 3 {
				t.Fatalf("attempts = %d, want 3 (two captive answers, then success)", n.Load())
			}
		})
	}
}

func TestACorruptNonHTMLSuccessIsNotRetried(t *testing.T) {
	t.Parallel()
	srv, n := captiveServer(t, 10, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte{0xff, 0xff, 0xff})
	})
	clock := newFakeWireClock()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30, Now: clock.Now, Sleep: clock.Sleep}
	err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
	trans, ok := errors.AsType[*TransientError](err)
	if !ok || trans.strike || n.Load() != 1 {
		t.Fatalf("err = %v attempts = %d, want one attempt and a non-strike transient error", err, n.Load())
	}
}

func refusedEndpoint(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return "http://" + addr
}

func TestSustainedOfflineWaitHoldsWithoutAStrikeThenGivesUp(t *testing.T) {
	t.Parallel()
	clock := newFakeWireClock()
	var states []string
	tr := &Transport{
		Version: "test", HTTP: NewHTTPClient(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30,
		MaxRetries: 1, InitialBackoff: time.Second, OfflineWait: 10 * time.Minute, Rand: func() float64 { return 0 },
		Now: clock.Now, Sleep: clock.Sleep, OnPauseState: func(state, _ string) { states = append(states, state) },
	}
	err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: refusedEndpoint(t), ProjectID: "p1", Account: "a", Body: []byte("x")})
	trans, ok := errors.AsType[*TransientError](err)
	if !ok || trans.strike {
		t.Fatalf("err = %v, want a non-strike transient error once the offline wait ran out", err)
	}
	slept := sumDurations(clock.take())
	if slept < 10*time.Minute || slept > 11*time.Minute {
		t.Fatalf("slept %v, want the 10m offline wait", slept)
	}
	if len(states) == 0 || states[0] != PauseStateOffline {
		t.Fatalf("pause states = %v, want offline", states)
	}
}

func TestInfiniteOfflineRecoversWhenTheNetworkReturns(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 4 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	clock := newFakeWireClock()
	var mu sync.Mutex
	var states []string
	tr := &Transport{
		Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30,
		MaxRetries: 1, InitialBackoff: time.Second, InfiniteOffline: true, Rand: func() float64 { return 0 },
		Now: clock.Now, Sleep: clock.Sleep, OnPauseState: func(state, _ string) {
			mu.Lock()
			states = append(states, state)
			mu.Unlock()
		},
	}
	if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	got := clock.take()
	want := []time.Duration{time.Second, 15 * time.Second, 30 * time.Second, time.Minute}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("sleeps = %v, want %v: one fast retry, then growing offline waits", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(states) < 2 || states[0] != PauseStateOffline || states[len(states)-1] != PauseStateRunning {
		t.Fatalf("pause states = %v, want offline then running", states)
	}
}

func TestAPerRequestTimeoutRetriesWhileTheParentContextLives(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if n.Add(1) == 1 {
			time.Sleep(300 * time.Millisecond)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 50 * time.Millisecond
	clock := newFakeWireClock()
	tr := &Transport{Version: "test", HTTP: client, SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30, Now: clock.Now, Sleep: clock.Sleep}
	if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if n.Load() < 2 {
		t.Fatalf("attempts = %d, want a retry after the per-request timeout", n.Load())
	}

	ctx, cancel := context.WithCancel(context.Background())
	blocked := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(blocked)
		time.Sleep(200 * time.Millisecond)
	}))
	defer slow.Close()
	go func() {
		<-blocked
		cancel()
	}()
	err := (&Transport{Version: "test", HTTP: slow.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}}).NewRoutePacer().Send(ctx, SendRequest{Endpoint: slow.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the parent's cancel returned without a retry", err)
	}
}
