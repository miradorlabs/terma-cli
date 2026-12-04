package history

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
		wait, _ := p.reserve(1 << 19)
		waits = append(waits, wait)
	}
	if waits[0] != 0 || waits[1] != 500*time.Millisecond || waits[2] != time.Second {
		t.Fatalf("waits = %v, want [0 500ms 1s]: each worker takes the next slot", waits)
	}
	_, early := p.reserve(1 << 19)
	_, late := p.reserve(1 << 19)
	p.release(early)
	p.release(late)
	if wait, _ := p.reserve(1); wait != 2*time.Second {
		t.Fatalf("wait after refunding both slots = %v, want 2s: the tail slot is refunded, the one reserved behind is kept", wait)
	}
	resume := clock.Add(30 * time.Second)
	p.gate.hold(resume)
	if wait, _ := p.reserve(1); wait != 30*time.Second {
		t.Fatalf("wait under a throttle = %v, want 30s", wait)
	}
	q := tr.NewRoutePacer()
	q.gate.hold(resume)
	q.gate.passed(resume)
	if wait, _ := q.reserve(1); wait != 0 {
		t.Fatalf("wait after the throttle passed = %v, want none", wait)
	}
	q.gate.hold(resume)
	q.gate.hold(clock.Add(10 * time.Second))
	q.gate.passed(clock.Add(10 * time.Second))
	if got := q.gate.get(); !got.Equal(resume) {
		t.Fatalf("gate = %v, want the later throttle %v kept", got, resume)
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
	if posted.Sub(held) < 900*time.Millisecond || checks != 2 {
		t.Fatalf("posted %v after another worker's 429 with %d pre-send checks, want it to wait out the gate and check again", posted.Sub(held), checks)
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
		if n := checks[i].Load(); n != 2 {
			t.Errorf("worker %d ran its checks %d times, want 2: once before and once after the 429 it was checking through", i, n)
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
	p.reserve(100 << 10)
	err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x"), BeforeAttempt: func(context.Context) error {
		checks++
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if posted.Sub(held) < 900*time.Millisecond || checks != 2 {
		t.Fatalf("posted %v after another worker's 429 with %d pre-send checks, want it to wait out the gate and check again", posted.Sub(held), checks)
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
