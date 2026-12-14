package history

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"time"
)

const (
	DefaultForegroundWireBytesPerSec    int64 = 1_000_000
	DefaultBackgroundWireBytesPerSec    int64 = 250_000
	DefaultForegroundDecodedBytesPerSec int64 = 8 << 20
	DefaultBackgroundDecodedBytesPerSec int64 = 4 << 20
	DefaultForegroundWorkers                  = 2
	DefaultBackgroundWorkers                  = 2
	fastForegroundWireBytesPerSec       int64 = 2_000_000
	slowWireBytesPerSec                 int64 = 125_000
	offlineWaitFloor                          = 15 * time.Second
	offlineWaitCeiling                        = 5 * time.Minute
	offlineJitterPct                          = 25
	maxSlotOverruns                           = 3
)

const (
	PauseStateRunning   = "running"
	PauseStateOffline   = "offline"
	PauseStateThrottled = "throttled"
)

type Rates struct {
	WireBytesPerSec    int64
	DecodedBytesPerSec int64
	Workers            int
}

func DefaultRates(background bool) Rates {
	if background {
		return RatesFor(DefaultBackgroundWireBytesPerSec, background)
	}
	return RatesFor(DefaultForegroundWireBytesPerSec, background)
}

func RatesFor(wireBytesPerSec int64, background bool) Rates {
	wire := max(wireBytesPerSec, 0)
	if background {
		r := Rates{WireBytesPerSec: wire, DecodedBytesPerSec: DefaultBackgroundDecodedBytesPerSec, Workers: DefaultBackgroundWorkers}
		if wire > 0 && wire <= slowWireBytesPerSec {
			r.Workers = 1
		}
		return r
	}
	r := Rates{WireBytesPerSec: wire, DecodedBytesPerSec: DefaultForegroundDecodedBytesPerSec, Workers: DefaultForegroundWorkers}
	switch {
	case wire == 0 || wire > fastForegroundWireBytesPerSec:
		r.Workers = 4
	case wire <= slowWireBytesPerSec:
		r.Workers = 1
	}
	return r
}

func (r Rates) String() string {
	if r.WireBytesPerSec == 0 {
		return "unlimited"
	}
	return fmt.Sprintf("%d B/s", r.WireBytesPerSec)
}

func (t *Transport) SetRates(r Rates) {
	t.WireBytesPerSec = max(r.WireBytesPerSec, 0)
	t.wireWorkers = max(r.Workers, 1)
	if r.DecodedBytesPerSec > 0 {
		t.BytesPerSec = r.DecodedBytesPerSec
	}
}

func NewHTTPClient() *http.Client {
	var tr http.RoundTripper
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	}
	return &http.Client{
		Timeout:   defaultRequestTimeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return fmt.Errorf("refusing redirect to %s: %w", req.URL.Redacted(), errNoRedirect)
		},
	}
}

func (t *Transport) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Transport) instant() instant {
	if t.mono != nil {
		return instant{wall: t.now().Round(0), mono: t.mono()}
	}
	return instantOf(t.now())
}

func (t *Transport) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if t.Sleep != nil {
		return t.Sleep(ctx, d)
	}
	return sleepWallAware(ctx, d, t.Now, t.onWake)
}

func (t *Transport) wakeHandler() *wakeNotifier {
	t.wakeOnce.Do(func() {
		t.wake = &wakeNotifier{fn: func() {
			if t.HTTP != nil {
				t.HTTP.CloseIdleConnections()
			}
			t.Keepalive.ForceBeat(RetryPhaseUpload)
		}}
	})
	return t.wake
}

func (t *Transport) onWake() {
	t.wakeHandler().fire(t.instant())
}

func (t *Transport) pauseState(state, lastErr string) {
	if t.OnPauseState != nil {
		t.OnPauseState(state, lastErr)
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (t *Transport) rate() int64 {
	if t.BytesPerSec > 0 {
		return t.BytesPerSec
	}
	return TargetBytesPerSec
}

func (t *Transport) paceDuration(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	return time.Duration(int64(n) * int64(time.Second) / t.rate())
}

type offlineState struct {
	since   instant
	backoff time.Duration
	paused  bool
}

func (s *sendAttempt) recovered() {
	if s.offline.paused {
		s.t.pauseState(PauseStateRunning, "")
	}
	s.offline = offlineState{}
}

func (s *sendAttempt) waitOffline(ctx context.Context, final error, status int, phase string) error {
	t := s.t
	now := t.instant()
	if s.offline.since.isZero() {
		s.offline.since = now
	}
	var wait time.Duration
	if s.netRetries < s.maxRetries {
		s.netRetries++
		wait = s.backoff
		s.backoff = min(s.backoff*2, s.maxBackoff)
	} else {
		elapsed := -remainingUntil(s.offline.since, now)
		if !t.InfiniteOffline && (t.OfflineWait <= 0 || elapsed >= t.OfflineWait) {
			return final
		}
		s.offline.backoff = min(max(s.offline.backoff*2, offlineWaitFloor), offlineWaitCeiling)
		randFloat := t.Rand
		if randFloat == nil {
			randFloat = rand.Float64
		}
		wait = positiveJitter(s.offline.backoff, offlineJitterPct, randFloat)
		if !t.InfiniteOffline {
			wait = min(wait, t.OfflineWait-elapsed)
		}
		if t.DeferRetry != nil {
			return t.DeferRetry(PauseStateOffline, wait)
		}
		s.offline.paused = true
		t.pauseState(PauseStateOffline, final.Error())
	}
	resumeAt := now.add(wait)
	s.p.gate.holdAt(resumeAt)
	err := t.Keepalive.sleep(ctx, wait, phase, status, t.sleep)
	s.p.gate.passedAt(resumeAt)
	return err
}
