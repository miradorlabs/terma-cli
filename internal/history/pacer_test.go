package history

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestTransportGzipsBodiesFromOneKiBWhenAsked(t *testing.T) {
	t.Parallel()
	random := make([]byte, 4<<10)
	_, _ = rand.Read(random)
	for _, tc := range []struct {
		name     string
		compress bool
		body     []byte
		gzipped  bool
	}{
		{"large compressible", true, bytes.Repeat([]byte("otlp-record "), 1<<10), true},
		{"exactly one KiB", true, bytes.Repeat([]byte("a"), 1024), true},
		{"just under one KiB", true, bytes.Repeat([]byte("a"), 1023), false},
		{"incompressible", true, random, false},
		{"not asked", false, bytes.Repeat([]byte("otlp-record "), 1<<10), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotEncoding string
			var got []byte
			var wire int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotEncoding = r.Header.Get("Content-Encoding")
				raw, _ := io.ReadAll(r.Body)
				wire = len(raw)
				got = raw
				if gotEncoding == "gzip" {
					zr, err := gzip.NewReader(bytes.NewReader(raw))
					if err != nil {
						t.Errorf("gzip reader: %v", err)
						return
					}
					got, _ = io.ReadAll(zr)
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()
			tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30, Compress: tc.compress}
			if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: tc.body}); err != nil {
				t.Fatal(err)
			}
			if (gotEncoding == "gzip") != tc.gzipped {
				t.Fatalf("Content-Encoding = %q, want gzipped=%v", gotEncoding, tc.gzipped)
			}
			if !bytes.Equal(got, tc.body) {
				t.Fatalf("server decoded %d bytes, want the original %d", len(got), len(tc.body))
			}
			if tc.gzipped && wire >= len(tc.body) {
				t.Fatalf("wire %d bytes, want fewer than %d", wire, len(tc.body))
			}
		})
	}
}

func TestPacerReservesSlotsAcrossWorkersAndHonorsAThrottleGate(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	tr := &Transport{BytesPerSec: 1 << 20, Now: func() time.Time { return clock }}
	p := tr.NewRoutePacer()
	var waits []time.Duration
	for range 3 {
		wait, _ := p.reserve(1<<19, 0)
		waits = append(waits, wait)
	}
	if waits[0] != 0 || waits[1] != 500*time.Millisecond || waits[2] != time.Second {
		t.Fatalf("waits = %v, want [0 500ms 1s]: each worker takes the next slot", waits)
	}
	_, early := p.reserve(1<<19, 0)
	_, late := p.reserve(1<<19, 0)
	p.release(early)
	p.release(late)
	if wait, _ := p.reserve(1, 0); wait != 2*time.Second {
		t.Fatalf("wait after refunding both slots = %v, want 2s: the tail slot is refunded, the one reserved behind is kept", wait)
	}
	resume := clock.Add(30 * time.Second)
	p.gate.hold(resume)
	if wait, _ := p.reserve(1, 0); wait != 30*time.Second {
		t.Fatalf("wait under a throttle = %v, want 30s", wait)
	}
	q := tr.NewRoutePacer()
	_, e0 := q.gate.snapshot()
	q.gate.hold(resume)
	_, e1 := q.gate.snapshot()
	q.gate.passed(resume)
	untilCleared, e2 := q.gate.snapshot()
	if !untilCleared.IsZero() || e1 <= e0 || e2 != e1 {
		t.Fatalf("gate after hold/passed = (%v, %d -> %d -> %d), want zero until and retained monotonic epoch", untilCleared, e0, e1, e2)
	}
	if wait, _ := q.reserve(1, 0); wait != 0 {
		t.Fatalf("wait after the throttle passed = %v, want none", wait)
	}
	q.gate.hold(resume)
	q.gate.hold(clock.Add(10 * time.Second))
	q.gate.passed(clock.Add(10 * time.Second))
	if got, e3 := q.gate.snapshot(); !got.Equal(resume) || e3 != e2+2 {
		t.Fatalf("gate = (%v, %d), want later throttle %v and epoch %d", got, e3, resume, e2+2)
	}
}

func TestA429PausesEveryWorkerOnTheRoute(t *testing.T) {
	t.Parallel()
	var (
		mu        sync.Mutex
		throttled time.Time
		after     []time.Duration
		calls     atomic.Int32
	)
	gotThrottle := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			mu.Lock()
			throttled = time.Now()
			mu.Unlock()
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			close(gotThrottle)
			return
		}
		mu.Lock()
		after = append(after, time.Since(throttled))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30, Rand: func() float64 { return 0 }}
	p := tr.NewRoutePacer()
	send := func() error {
		return p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := send(); err != nil {
			t.Error(err)
		}
	})
	<-gotThrottle
	time.Sleep(50 * time.Millisecond)
	for range 3 {
		wg.Go(func() {
			if err := send(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(after) != 4 {
		t.Fatalf("requests after the 429 = %d, want 4", len(after))
	}
	for _, d := range after {
		if d < 900*time.Millisecond {
			t.Fatalf("a request went out %v after the 429, want every worker to wait out Retry-After: 1", d)
		}
	}
}

func TestAWorkerWhosePreflightSpansA429ChecksAgainAfterIt(t *testing.T) {
	t.Parallel()
	var posted time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posted = time.Now()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30}
	p := tr.NewRoutePacer()
	var held time.Time
	var checks int
	err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x"), BeforeAttempt: func(context.Context) error {
		if checks++; checks == 1 {
			held = time.Now()
			p.gate.hold(held.Add(time.Second))
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if posted.Sub(held) < 900*time.Millisecond || checks != 3 {
		t.Fatalf("posted %v after another worker's 429 with %d pre-send checks, want it to wait out the gate, check again, and check once more right before the post", posted.Sub(held), checks)
	}
}

func TestEveryWorkerInPreflightDuringA429ChecksAgainAfterIt(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var posts []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		posts = append(posts, time.Now())
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30}
	p := tr.NewRoutePacer()
	entered := make(chan struct{}, 3)
	go429 := make(chan struct{})
	checks := make([]atomic.Int32, 3)
	var wg sync.WaitGroup
	for i := range checks {
		wg.Go(func() {
			if err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x"), BeforeAttempt: func(context.Context) error {
				if checks[i].Add(1) == 1 {
					entered <- struct{}{}
					<-go429
				}
				return nil
			}}); err != nil {
				t.Error(err)
			}
		})
	}
	for range checks {
		<-entered
	}
	held := time.Now()
	p.gate.hold(held.Add(time.Second))
	close(go429)
	wg.Wait()
	for i := range checks {
		if n := checks[i].Load(); n != 3 {
			t.Errorf("worker %d ran its checks %d times, want 3: once before the 429 it was checking through, once after it, and once right before the post", i, n)
		}
	}
	for _, at := range posts {
		if at.Sub(held) < 900*time.Millisecond {
			t.Fatalf("a worker posted %v after the 429, want every worker to wait it out", at.Sub(held))
		}
	}
}

func TestAWorkerWaitingOnItsPaceSlotStillWaitsOutALater429(t *testing.T) {
	t.Parallel()
	var posted time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posted = time.Now()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 20}
	p := tr.NewRoutePacer()
	var held time.Time
	var paced, checks int
	tr.Sleep = func(ctx context.Context, d time.Duration) error {
		if paced++; paced == 1 {
			held = time.Now()
			p.gate.hold(held.Add(time.Second))
		}
		return sleepContext(ctx, d)
	}
	p.reserve(100<<10, 0)
	err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x"), BeforeAttempt: func(context.Context) error {
		checks++
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if posted.Sub(held) < 900*time.Millisecond || checks != 3 {
		t.Fatalf("posted %v after another worker's 429 with %d pre-send checks, want it to wait out the gate, check again, and check once more right before the post", posted.Sub(held), checks)
	}
}

func TestSlowPreflightChecksDoNotBunchUploadsIntoA429(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	tokens, last := float64(8<<20), time.Time{}
	var throttled atomic.Int32
	var arrivals []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		now := time.Now()
		if !last.IsZero() {
			tokens = min(8<<20, tokens+now.Sub(last).Seconds()*(2<<20))
		}
		last = now
		ok := tokens >= float64(len(body))
		if ok {
			tokens -= float64(len(body))
			arrivals = append(arrivals, now)
		}
		mu.Unlock()
		if !ok {
			throttled.Add(1)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, Rand: func() float64 { return 0 }}
	p := tr.NewRoutePacer()
	body := make([]byte, 3<<20)
	var wg sync.WaitGroup
	for _, delay := range []time.Duration{750 * time.Millisecond, 375 * time.Millisecond, 0} {
		wg.Go(func() {
			first := true
			if err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: body, BeforeAttempt: func(context.Context) error {
				if first {
					first = false
					time.Sleep(delay)
				}
				return nil
			}}); err != nil {
				t.Error(err)
			}
		})
		time.Sleep(10 * time.Millisecond)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if throttled.Load() != 0 || len(arrivals) != 3 {
		t.Fatalf("server 429s %d, accepted %d: three 3 MiB uploads at 8 MiB/s must stay under a 2 MiB/s, 8 MiB-burst limit when two preflights are slow", throttled.Load(), len(arrivals))
	}
	for i := 1; i < len(arrivals); i++ {
		if gap := arrivals[i].Sub(arrivals[i-1]); gap < 200*time.Millisecond {
			t.Fatalf("uploads %d and %d arrived %v apart, want them paced about 375 ms apart, not bunched", i, i+1, gap)
		}
	}
}

type blockingSignIn struct {
	blocked atomic.Bool
	onEnter func()
	release <-chan struct{}
	token   string
}

func (s *blockingSignIn) Account() string { return "a" }

func (s *blockingSignIn) Token(ctx context.Context, _ string) (string, error) {
	if s.blocked.CompareAndSwap(false, true) {
		if s.onEnter != nil {
			s.onEnter()
		}
		if s.release != nil {
			select {
			case <-s.release:
			case <-ctx.Done():
			}
		}
	}
	return s.token, nil
}

func (s *blockingSignIn) Refused(context.Context, string) {}
func (s *blockingSignIn) Retired(string)                  {}

func TestSlowCredentialSpanningShort429RechecksBeforeAttempt(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	inCred := make(chan struct{})
	gateDone := make(chan struct{})
	var checks atomic.Int32
	var policyChanged atomic.Bool

	signIn := &blockingSignIn{
		onEnter: func() { close(inCred) },
		release: gateDone,
		token:   "tok",
	}
	tr := &Transport{
		Version:     "test",
		HTTP:        srv.Client(),
		SignIn:      signIn,
		BytesPerSec: 1 << 30,
		Rand:        func() float64 { return 0 },
	}
	p := tr.NewRoutePacer()

	done := make(chan error, 1)
	go func() {
		done <- p.Send(context.Background(), SendRequest{
			Endpoint:  srv.URL,
			ProjectID: "p1",
			Account:   "a",
			Body:      []byte("payload"),
			BeforeAttempt: func(context.Context) error {
				checks.Add(1)
				if policyChanged.Load() {
					return &preAttemptStopError{skipReason: SkipPolicyChanged, reason: "policy changed"}
				}
				return nil
			},
		})
	}()

	<-inCred
	resumeAt := time.Now().Add(20 * time.Millisecond)
	p.gate.hold(resumeAt)
	policyChanged.Store(true)
	time.Sleep(30 * time.Millisecond)
	p.gate.passed(resumeAt)
	close(gateDone)

	err := <-done
	var stopErr *preAttemptStopError
	if !errors.As(err, &stopErr) || stopErr.skipReason != SkipPolicyChanged {
		t.Fatalf("err = %v, want SkipPolicyChanged stop after short 429 during credential lookup", err)
	}
	if posts.Load() != 0 || checks.Load() != 2 {
		t.Fatalf("posts=%d checks=%d, want 0 posts and 2 BeforeAttempt checks", posts.Load(), checks.Load())
	}
}

type paceSpanRig struct {
	calls         atomic.Int32
	paceSleeps    atomic.Int32
	got429        atomic.Bool
	policyChanged atomic.Bool
	stalePosts    atomic.Int32
	clockMu       sync.Mutex
	frozen        bool
	frozenAt      time.Time
	threeSleeping chan struct{}
	gateHeld      chan struct{}
	gateCleared   chan struct{}
	gateHeldOnce  sync.Once
	gateClearOnce sync.Once
}

func newPaceSpanRig() *paceSpanRig {
	return &paceSpanRig{
		frozen:        true,
		frozenAt:      time.Now(),
		threeSleeping: make(chan struct{}),
		gateHeld:      make(chan struct{}),
		gateCleared:   make(chan struct{}),
	}
}

func (r *paceSpanRig) now() time.Time {
	r.clockMu.Lock()
	defer r.clockMu.Unlock()
	if r.frozen {
		return r.frozenAt
	}
	return time.Now()
}

func (r *paceSpanRig) unfreeze() {
	r.clockMu.Lock()
	r.frozen = false
	r.clockMu.Unlock()
}

func (r *paceSpanRig) sleep(ctx context.Context, d time.Duration) error {
	if r.got429.Load() && d == time.Second {
		r.policyChanged.Store(true)
		r.gateHeldOnce.Do(func() { close(r.gateHeld) })
		return sleepContext(ctx, d)
	}
	if r.paceSleeps.Add(1) == 3 {
		r.unfreeze()
		close(r.threeSleeping)
		select {
		case <-r.gateCleared:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case <-r.gateHeld:
	case <-ctx.Done():
		return ctx.Err()
	}
	return sleepContext(ctx, d)
}

func (r *paceSpanRig) markGateCleared() {
	r.gateClearOnce.Do(func() { close(r.gateCleared) })
}

func (r *paceSpanRig) serve(w http.ResponseWriter, req *http.Request) {
	_, _ = io.ReadAll(req.Body)
	if r.calls.Add(1) == 1 {
		select {
		case <-r.threeSleeping:
		case <-req.Context().Done():
			return
		}
		r.got429.Store(true)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	if r.policyChanged.Load() {
		r.stalePosts.Add(1)
	}
	w.WriteHeader(http.StatusOK)
}

func TestPaceSleepSpanningShort429RechecksPolicyAcrossFourWorkers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	rig := newPaceSpanRig()
	srv := httptest.NewServer(http.HandlerFunc(rig.serve))
	defer srv.Close()

	tr := &Transport{
		Version:     "test",
		HTTP:        srv.Client(),
		SignIn:      &fakeSignIn{account: "a", tokens: []string{"t"}},
		BytesPerSec: TargetBytesPerSec,
		Rand:        func() float64 { return 0 },
		Now:         rig.now,
		Sleep:       rig.sleep,
	}
	p := tr.NewRoutePacer()
	body := make([]byte, MaxRequestBytes)

	var checks [4]atomic.Int32
	var errs [4]error
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			errs[i] = p.Send(ctx, SendRequest{
				Endpoint:  srv.URL,
				ProjectID: "p1",
				Account:   "a",
				Body:      body,
				BeforeAttempt: func(context.Context) error {
					checks[i].Add(1)
					if rig.policyChanged.Load() {
						rig.markGateCleared()
						return &preAttemptStopError{skipReason: SkipPolicyChanged, reason: "policy changed"}
					}
					return nil
				},
			})
		})
	}
	wg.Wait()

	if rig.stalePosts.Load() != 0 {
		t.Fatalf("stale posts after policy change during 429 = %d, want 0 (checks=[%d,%d,%d,%d] errs=%v)",
			rig.stalePosts.Load(), checks[0].Load(), checks[1].Load(), checks[2].Load(), checks[3].Load(), errs)
	}
	for i := range 4 {
		var stopErr *preAttemptStopError
		if !errors.As(errs[i], &stopErr) || stopErr.skipReason != SkipPolicyChanged {
			t.Fatalf("worker %d err = %v, want SkipPolicyChanged", i, errs[i])
		}
		if got := checks[i].Load(); got < 2 || got > 3 {
			t.Fatalf("worker %d checks = %d, want 2 or 3", i, got)
		}
	}
}

func TestUploadRechecksPolicyWhenPaceSleepOutlasts429(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	rig := newPaceSpanRig()
	srv := httptest.NewServer(http.HandlerFunc(rig.serve))
	defer srv.Close()

	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stub := numberedSessions("", 8, now)
	pad := strings.Repeat("p", 4000)
	for _, segs := range stub.segments {
		for i := range segs {
			lr := segs[i].NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
			lr.Body = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: pad}}
		}
	}
	opts, _ := queueTestOpts(t, srv, UploadWorkers, stub)
	opts.Transport.BytesPerSec = 9000
	opts.Transport.Rand = func() float64 { return 0 }
	opts.Transport.Now = rig.now
	opts.Transport.Sleep = rig.sleep
	origState := opts.State
	changedState := origState
	changedState.Projects = append([]routing.Project(nil), origState.Projects...)
	changedState.Projects[0].Policy.IncludePrompts = false
	opts.ReloadState = func() (routing.State, error) {
		if rig.policyChanged.Load() {
			rig.markGateCleared()
			time.Sleep(300 * time.Millisecond)
			return changedState, nil
		}
		return origState, nil
	}

	sum, err := Upload(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rig.stalePosts.Load() != 0 || sum.SentSessions != 0 {
		t.Fatalf("stalePosts=%d sent=%d skipped=%+v issues=%+v, want 0 posts after policy change during 429",
			rig.stalePosts.Load(), sum.SentSessions, sum.SkippedSessions, sum.ProjectIssues)
	}
	if sum.SkippedSessions[SkipPolicyChanged] != 8 {
		t.Fatalf("SkippedSessions[SkipPolicyChanged] = %d, want 8", sum.SkippedSessions[SkipPolicyChanged])
	}
}

func TestOverBudget429BumpsEpochForPeerInCredential(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var calls atomic.Int32
	var stalePosts atomic.Int32
	var policyChanged atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if policyChanged.Load() {
			stalePosts.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	inCred := make(chan struct{})
	releaseCred := make(chan struct{})
	signIn := &blockingSignIn{
		onEnter: func() { close(inCred) },
		release: releaseCred,
		token:   "tok",
	}
	tr := &Transport{
		Version:     "test",
		HTTP:        srv.Client(),
		SignIn:      signIn,
		BytesPerSec: 1 << 30,
		Rand:        func() float64 { return 0 },
	}
	p := tr.NewRoutePacer()

	var peerChecks atomic.Int32
	peerDone := make(chan error, 1)
	go func() {
		peerDone <- p.Send(ctx, SendRequest{
			Endpoint:  srv.URL,
			ProjectID: "p1",
			Account:   "a",
			Body:      []byte("peer"),
			BeforeAttempt: func(context.Context) error {
				peerChecks.Add(1)
				if policyChanged.Load() {
					return &preAttemptStopError{skipReason: SkipPolicyChanged, reason: "policy changed"}
				}
				return nil
			},
		})
	}()

	<-inCred
	overBudgetErr := p.Send(ctx, SendRequest{
		Endpoint:  srv.URL,
		ProjectID: "p1",
		Account:   "a",
		Body:      []byte("first"),
	})
	var transErr *TransientError
	if !errors.As(overBudgetErr, &transErr) {
		t.Fatalf("over-budget 429 err = %v, want *TransientError", overBudgetErr)
	}
	policyChanged.Store(true)
	close(releaseCred)

	peerErr := <-peerDone
	var stopErr *preAttemptStopError
	if !errors.As(peerErr, &stopErr) || stopErr.skipReason != SkipPolicyChanged {
		t.Fatalf("peer err = %v, want SkipPolicyChanged after over-budget 429", peerErr)
	}
	if stalePosts.Load() != 0 || peerChecks.Load() != 2 {
		t.Fatalf("stalePosts=%d peerChecks=%d, want 0 stale posts and 2 BeforeAttempt checks", stalePosts.Load(), peerChecks.Load())
	}
}

func TestOverlapping429ExtendsGateWaitBeforeBeforeAttempt(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var p *RoutePacer
	start := time.Now()
	var sleeps, checks int
	var firstCheck time.Time
	tr := &Transport{
		Version:     "test",
		HTTP:        srv.Client(),
		SignIn:      &fakeSignIn{account: "a", tokens: []string{"t"}},
		BytesPerSec: 1 << 30,
		Sleep: func(ctx context.Context, d time.Duration) error {
			sleeps++
			if sleeps == 1 {
				p.gate.hold(start.Add(400 * time.Millisecond))
			}
			return sleepContext(ctx, d)
		},
	}
	p = tr.NewRoutePacer()
	p.gate.hold(start.Add(150 * time.Millisecond))

	err := p.Send(context.Background(), SendRequest{
		Endpoint:  srv.URL,
		ProjectID: "p1",
		Account:   "a",
		Body:      []byte("x"),
		BeforeAttempt: func(context.Context) error {
			if checks == 0 {
				firstCheck = time.Now()
			}
			checks++
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if checks != 2 || firstCheck.Sub(start) < 350*time.Millisecond {
		t.Fatalf("checks=%d firstCheck=%v after start, want 2 BeforeAttempt checks (before the credential and right before the post), both after the extended 400ms gate", checks, firstCheck.Sub(start))
	}
}
