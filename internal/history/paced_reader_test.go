package history

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeWireClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func newFakeWireClock() *fakeWireClock {
	return &fakeWireClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeWireClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeWireClock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func (c *fakeWireClock) take() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.sleeps
	c.sleeps = nil
	return out
}

func sumDurations(ds []time.Duration) time.Duration {
	var total time.Duration
	for _, d := range ds {
		total += d
	}
	return total
}

func drainServer(t *testing.T, check func(*http.Request, []byte)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if check != nil {
			check(r, body)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWireDebtFromAnOversizedChunkCarriesAcrossProjects(t *testing.T) {
	t.Parallel()
	srv := drainServer(t, nil)
	clock := newFakeWireClock()
	tr := &Transport{
		Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}},
		BytesPerSec: 1 << 30, WireBytesPerSec: 32_000, Now: clock.Now, Sleep: clock.Sleep,
	}
	big := make([]byte, 3_500_000)
	if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: big}); err != nil {
		t.Fatal(err)
	}
	if streamed := sumDurations(clock.take()); streamed > bodyStreamDeadline+time.Second {
		t.Fatalf("streaming a 3.5 MB body took %v, want at most %v so the gateway never times the body out", streamed, bodyStreamDeadline)
	}
	if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p2", Account: "a", Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	waits := clock.take()
	if len(waits) == 0 || waits[0] < 80*time.Second {
		t.Fatalf("next project's pre-send waits = %v, want the oversized chunk's wire debt (about 109s minus the 20s already streamed) carried over", waits)
	}
}

func TestPacedBodyKeepsContentLengthAndStaysUnchunked(t *testing.T) {
	t.Parallel()
	body := make([]byte, 200_000)
	for i := range body {
		body[i] = byte(i)
	}
	var gotLen atomic.Int64
	var chunked atomic.Bool
	srv := drainServer(t, func(r *http.Request, got []byte) {
		gotLen.Store(r.ContentLength)
		chunked.Store(len(r.TransferEncoding) > 0)
		if len(got) != len(body) {
			t.Errorf("server read %d bytes, want %d", len(got), len(body))
		}
	})
	clock := newFakeWireClock()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30, WireBytesPerSec: 100_000, Now: clock.Now, Sleep: clock.Sleep}
	if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: body}); err != nil {
		t.Fatal(err)
	}
	if gotLen.Load() != int64(len(body)) || chunked.Load() {
		t.Fatalf("Content-Length = %d chunked = %v, want %d and not chunked", gotLen.Load(), chunked.Load(), len(body))
	}
	streamed := sumDurations(clock.take())
	want := byteDuration(int64(len(body))-wireBurstBytes, 100_000)
	if streamed < want-50*time.Millisecond || streamed > want+50*time.Millisecond {
		t.Fatalf("streamed in %v, want about %v at 100 kB/s after the 32 KiB burst", streamed, want)
	}
}

func TestReservingAPaceSlotDoesNotChargeTheWireUntilBytesFlow(t *testing.T) {
	t.Parallel()
	clock := newFakeWireClock()
	tr := &Transport{BytesPerSec: 1 << 20, WireBytesPerSec: 10_000, Now: clock.Now, Sleep: clock.Sleep}
	p := tr.NewRoutePacer()
	_, s := p.reserve(1<<20, 1<<20)
	p.release(s)
	if debt := tr.wire.debt(tr.instant(), tr.WireBytesPerSec); debt != 0 {
		t.Fatalf("wire debt after a released reservation = %v, want 0 (no phantom wire debt)", debt)
	}
	if wait, _ := p.reserve(1, 0); wait != 0 {
		t.Fatalf("decoded wait after release = %v, want 0", wait)
	}
}

func TestAnAbandonedOversizedBodyRefundsItsUnsentWireDebt(t *testing.T) {
	t.Parallel()
	clock := newFakeWireClock()
	tr := &Transport{WireBytesPerSec: 32_000, Now: clock.Now, Sleep: clock.Sleep}
	body := make([]byte, 3_000_000)
	r := tr.newPacedReader(context.Background(), body, true)
	if !r.floored {
		t.Fatalf("reqRate = %d, want the 20s floor above the %d B/s wire rate", r.reqRate, r.rate)
	}
	buf := make([]byte, 64<<10)
	if _, err := r.Read(buf); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	_ = r.Close()
	debt := tr.wire.debt(tr.instant(), tr.WireBytesPerSec)
	if debt > time.Second {
		t.Fatalf("wire debt after abandoning the body = %v, want only the bytes actually read charged", debt)
	}
}

func TestACanceledQuantumWaitIsRefunded(t *testing.T) {
	t.Parallel()
	clock := newFakeWireClock()
	tr := &Transport{WireBytesPerSec: 10_000, Now: clock.Now, Sleep: func(context.Context, time.Duration) error { return context.Canceled }}
	r := tr.newPacedReader(context.Background(), make([]byte, 100_000), true)
	buf := make([]byte, 16<<10)
	for {
		if _, err := r.Read(buf); err != nil {
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			break
		}
	}
	if debt := tr.wire.debt(tr.instant(), tr.WireBytesPerSec); debt > byteDuration(int64(len(buf)), 10_000) {
		t.Fatalf("wire debt after a canceled wait = %v, want the canceled quantum refunded", debt)
	}
}

func TestTwoWorkersShareOneWireBucket(t *testing.T) {
	t.Parallel()
	srv := drainServer(t, nil)
	const rate = 400_000
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: 1 << 30, WireBytesPerSec: rate}
	p := tr.NewRoutePacer()
	body := make([]byte, 100_000)
	start := time.Now()
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: body}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	want := byteDuration(2*int64(len(body))-wireBurstBytes, rate)
	if got := time.Since(start); got < want-50*time.Millisecond {
		t.Fatalf("two workers finished in %v, want at least %v: they share one transport-wide wire bucket", got, want)
	}
}

func TestUnlimitedWireKeepsTheDecodedCap(t *testing.T) {
	t.Parallel()
	srv := drainServer(t, nil)
	clock := newFakeWireClock()
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, Now: clock.Now, Sleep: clock.Sleep}
	tr.SetRates(RatesFor(0, false))
	if tr.WireBytesPerSec != 0 || tr.BytesPerSec != DefaultForegroundDecodedBytesPerSec {
		t.Fatalf("rates = wire %d decoded %d, want unlimited wire and the 8 MiB/s decoded cap", tr.WireBytesPerSec, tr.BytesPerSec)
	}
	p := tr.NewRoutePacer()
	for range 2 {
		if err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: make([]byte, 1<<20)}); err != nil {
			t.Fatal(err)
		}
	}
	if got := clock.take(); len(got) != 1 || got[0] != 125*time.Millisecond {
		t.Fatalf("sleeps = %v, want one 125ms decoded pace", got)
	}
}

func TestRatesForPicksWorkersFromTheWireRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		wire       int64
		background bool
		workers    int
		decoded    int64
	}{
		{DefaultForegroundWireBytesPerSec, false, 2, 8 << 20},
		{2_000_000, false, 2, 8 << 20},
		{2_000_001, false, 4, 8 << 20},
		{125_000, false, 1, 8 << 20},
		{32_000, false, 1, 8 << 20},
		{0, false, 4, 8 << 20},
		{DefaultBackgroundWireBytesPerSec, true, 2, 4 << 20},
		{125_000, true, 1, 4 << 20},
		{0, true, 2, 4 << 20},
	} {
		got := RatesFor(tc.wire, tc.background)
		if got.Workers != tc.workers || got.DecodedBytesPerSec != tc.decoded || got.WireBytesPerSec != tc.wire {
			t.Errorf("RatesFor(%d, %v) = %+v, want workers %d decoded %d", tc.wire, tc.background, got, tc.workers, tc.decoded)
		}
	}
	if fg, bg := DefaultRates(false), DefaultRates(true); fg.WireBytesPerSec != 1_000_000 || bg.WireBytesPerSec != 250_000 {
		t.Fatalf("defaults = %+v / %+v, want 8 Mbps foreground and 2 Mbps background", fg, bg)
	}
}

func TestBodyFloorAccountsForConcurrentWorkers(t *testing.T) {
	t.Parallel()
	for _, rate := range []int64{32_000, 125_000, 250_000, 1_000_000} {
		for _, workers := range []int{1, 2, 4} {
			for _, n := range []int{16 << 10, 256 << 10, 600 << 10, 3 << 20} {
				reqRate, floored := requestRate(rate, workers, n)
				if floored {
					if d := byteDuration(int64(n), reqRate); d > bodyStreamDeadline {
						t.Errorf("rate=%d workers=%d body=%d floored at %d B/s takes %v", rate, workers, n, reqRate, d)
					}
					continue
				}
				if d := byteDuration(int64(n), rate/int64(workers)); d > bodyStreamDeadline {
					t.Errorf("rate=%d workers=%d body=%d shares the bucket and takes %v with every worker busy", rate, workers, n, d)
				}
			}
		}
	}
	tr := &Transport{}
	tr.SetRates(Rates{WireBytesPerSec: 32_000, Workers: 2})
	if r := tr.newPacedReader(context.Background(), make([]byte, 600<<10), false); !r.floored {
		t.Fatalf("a 600 KiB body at 32 kB/s shared by 2 workers is not floored (reqRate %d)", r.reqRate)
	}
}
