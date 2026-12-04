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
		{"exactly one KiB", true, bytes.Repeat([]byte("a"), gzipMinBytes), true},
		{"just under one KiB", true, bytes.Repeat([]byte("a"), gzipMinBytes-1), false},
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
	if wait, _ := p.reserve(1); wait != 2500*time.Millisecond {
		t.Fatalf("wait after refunding a slot another worker reserved behind = %v, want 2.5s: only the tail slot is refunded", wait)
	}
	p.release(late)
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

func TestAWorkerThatReservedBeforeA429StillWaitsItOut(t *testing.T) {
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
