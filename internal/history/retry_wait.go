package history

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	offlineFastRetries     = 4
	offlineFastBase        = time.Second
	offlineSustainedBase   = 15 * time.Second
	offlineSustainedMax    = 5 * time.Minute
	MaxOfflineDeferrals    = 5
	throttleWaitBudget     = 30 * time.Minute
	defaultThrottleBackoff = 5 * time.Second
	maxFallbackBackoff     = 2 * time.Minute
	maxFallbackShift       = 5
	keepaliveInterval      = 30 * time.Second
	throttleJitterPct      = 25
	retryAfterCeiling      = 24 * time.Hour
	legacyOTLPLogsPath     = "/v1/logs"
	legacyOTLPTracesPath   = "/v1/traces"
	reasonOrgNotAccessible = "ORG_NOT_ACCESSIBLE"
)

const (
	RetryPhaseHoldings = "holdings"
	RetryPhaseUpload   = "upload"
	RetryPhaseSignIn   = "sign_in"
	RetryPhaseDiscover = "discover"
)

type RetryWaitEvent struct {
	Phase   string
	Status  int
	Wait    time.Duration
	Elapsed time.Duration
}

type RetryWaitFunc func(RetryWaitEvent)

type retryAction int

const (
	actionExistingError retryAction = iota
	actionInspectSuccess
	actionFallbackLegacy
	actionRefreshAuth
	actionRetryThrottle
	actionRetryNetwork
)

func classifyHTTPResponse(status int, bodyReason string, usedHistoricalPath, canRefresh401, consecutive401 bool) retryAction {
	switch {
	case bodyReason == sendas.ReasonSignInRetired || bodyReason == reasonOrgNotAccessible:
		return actionExistingError
	case status/100 == 2:
		return actionInspectSuccess
	case status == http.StatusNotFound && usedHistoricalPath:
		return actionFallbackLegacy
	case status == http.StatusUnauthorized && canRefresh401 && !consecutive401:
		return actionRefreshAuth
	case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
		return actionRetryThrottle
	case status == http.StatusRequestTimeout || status >= 500:
		return actionRetryNetwork
	}
	return actionExistingError
}

func legacyPath(path string) string {
	switch path {
	case otlpLogsPath:
		return legacyOTLPLogsPath
	case otlpTracesPath:
		return legacyOTLPTracesPath
	}
	return path
}

func positiveJitter(base time.Duration, pct int, randFloat func() float64) time.Duration {
	if base <= 0 {
		return 0
	}
	r := min(max(randFloat(), 0), 1)
	return base + time.Duration(r*float64(pct)/100*float64(base))
}

type RetryScheduler interface {
	OfflineDeferrals() int
	Recovered()
	DeferRetry(state string, wait time.Duration) error
}

type offlineTracker struct {
	since       instant
	fastRetries int
	fastBackoff time.Duration
	maxBackoff  time.Duration
	limit       time.Duration
	infinite    bool
	elapsed     time.Duration
	attempt     int
	rand        func() float64
}

func newOfflineTracker(wait time.Duration, set, infinite bool, random func() float64) offlineTracker {
	if wait == 0 && !set {
		wait = -1
	}
	if random == nil {
		random = rand.Float64
	}
	return offlineTracker{limit: wait, infinite: infinite, rand: random, fastRetries: offlineFastRetries, fastBackoff: offlineFastBase, maxBackoff: defaultMaxBackoff}
}

func (o *offlineTracker) accountAttempt(started, now instant, retry RetryScheduler) {
	if o.since.isZero() {
		o.since = started
		if retry != nil {
			if n := retry.OfflineDeferrals(); n > 0 {
				o.attempt = o.fastRetries + min(n, MaxOfflineDeferrals)
			}
		}
	}
	o.elapsed = max(o.elapsed, -remainingUntil(o.since, now))
}

func (o *offlineTracker) next() (time.Duration, bool) {
	bounded := !o.infinite && o.limit >= 0
	if bounded && o.elapsed >= o.limit {
		return 0, false
	}
	var base time.Duration
	if o.attempt < o.fastRetries {
		base = o.fastBackoff
		o.fastBackoff = min(o.fastBackoff*2, o.maxBackoff)
	} else {
		if !o.infinite && o.limit < 0 {
			return 0, false
		}
		base = min(offlineSustainedBase<<min(o.attempt-o.fastRetries, MaxOfflineDeferrals), offlineSustainedMax)
	}
	o.attempt++
	wait := min(positiveJitter(base, throttleJitterPct, o.rand), offlineSustainedMax)
	if bounded {
		wait = min(wait, o.limit-o.elapsed)
	}
	o.elapsed += wait
	return wait, true
}

type throttleTracker struct {
	budget   time.Duration
	elapsed  time.Duration
	attempt  int
	rand     func() float64
	infinite bool
}

func newThrottleTracker(randFloat func() float64) *throttleTracker {
	return newThrottleTrackerFor(randFloat, false)
}

func newThrottleTrackerFor(randFloat func() float64, infinite bool) *throttleTracker {
	if randFloat == nil {
		randFloat = rand.Float64
	}
	return &throttleTracker{budget: throttleWaitBudget, rand: randFloat, infinite: infinite}
}

func (tt *throttleTracker) next(retryAfter time.Duration) (time.Duration, bool) {
	base := retryAfter
	if base <= 0 {
		base = min(defaultThrottleBackoff<<min(tt.attempt, maxFallbackShift), maxFallbackBackoff)
	}
	tt.attempt++
	if tt.infinite {
		return min(positiveJitter(base, throttleJitterPct, tt.rand), retryAfterCeiling), true
	}
	wait := positiveJitter(base, throttleJitterPct, tt.rand)
	if tt.elapsed+wait > tt.budget {
		return wait, false
	}
	tt.elapsed += wait
	return wait, true
}

type Keepalive struct {
	emit        RetryWaitFunc
	interval    time.Duration
	now         func() time.Time
	after       func(time.Duration) (<-chan time.Time, func())
	mu          sync.Mutex
	lastEmit    time.Time
	activeWaits atomic.Int32
}

func NewKeepalive(emit RetryWaitFunc, every time.Duration) *Keepalive {
	if emit == nil {
		return nil
	}
	if every <= 0 {
		every = keepaliveInterval
	}
	return newKeepalive(emit, every, time.Now, realAfter)
}

func newKeepalive(emit RetryWaitFunc, interval time.Duration, now func() time.Time, after func(time.Duration) (<-chan time.Time, func())) *Keepalive {
	return &Keepalive{emit: emit, interval: interval, now: now, after: after, lastEmit: now()}
}

func realAfter(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

func (k *Keepalive) Mark() {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.lastEmit = k.now()
}

func (k *Keepalive) untilDue() time.Duration {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.lastEmit.Add(k.interval).Sub(k.now())
}

func (k *Keepalive) fire(ev RetryWaitEvent) {
	k.mu.Lock()
	now := k.now()
	due := !now.Before(k.lastEmit.Add(k.interval))
	if due {
		k.lastEmit = now
	}
	k.mu.Unlock()
	if due {
		k.emit(ev)
	}
}

func (k *Keepalive) ForceBeat(phase string) {
	if k == nil {
		return
	}
	k.mu.Lock()
	k.lastEmit = k.now()
	k.mu.Unlock()
	k.emit(RetryWaitEvent{Phase: phase})
}

func (k *Keepalive) ActiveWaits() int {
	if k == nil {
		return 0
	}
	return int(k.activeWaits.Load())
}

func (k *Keepalive) StartHeartbeat(ctx context.Context, phase func() string) func() {
	if k == nil {
		return func() {}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	start := k.now()
	go func() {
		defer close(done)
		for {
			d := k.untilDue()
			if d <= 0 && k.ActiveWaits() > 0 {
				d = min(k.interval, time.Second)
			}
			fired, cancel := k.after(max(d, 0))
			select {
			case <-stop:
				cancel()
				return
			case <-ctx.Done():
				cancel()
				return
			case <-fired:
			}
			select {
			case <-stop:
				return
			default:
			}
			if k.ActiveWaits() == 0 {
				k.fire(RetryWaitEvent{Phase: phase(), Elapsed: k.now().Sub(start)})
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(stop) })
		<-done
	}
}

func (k *Keepalive) sleep(ctx context.Context, total time.Duration, phase string, status int, sleepFn func(context.Context, time.Duration) error) error {
	if k == nil || total <= 0 {
		return sleepFn(ctx, total)
	}
	k.activeWaits.Add(1)
	defer k.activeWaits.Add(-1)
	wallEnd := k.now().Round(0).Add(total)
	var elapsed time.Duration
	for {
		step := min(total-elapsed, wallEnd.Sub(k.now().Round(0)))
		if step <= 0 {
			return ctx.Err()
		}
		gap := k.untilDue()
		if gap >= step {
			return sleepFn(ctx, step)
		}
		if gap > 0 {
			if err := sleepFn(ctx, gap); err != nil {
				return err
			}
			elapsed += gap
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		k.fire(RetryWaitEvent{Phase: phase, Status: status, Wait: total, Elapsed: elapsed})
	}
}

func (k *Keepalive) runInFlight(ctx context.Context, phase string, fn func()) {
	if k == nil {
		fn()
		return
	}
	k.activeWaits.Add(1)
	defer k.activeWaits.Add(-1)
	stop, done := make(chan struct{}), make(chan struct{})
	start := k.now()
	go func() {
		defer close(done)
		for {
			fired, cancel := k.after(max(k.untilDue(), 0))
			select {
			case <-stop:
				cancel()
				return
			case <-ctx.Done():
				cancel()
				return
			case <-fired:
			}
			select {
			case <-stop:
				return
			default:
			}
			k.fire(RetryWaitEvent{Phase: phase, Elapsed: k.now().Sub(start)})
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()
	fn()
}

func parseRetryAfter(v string, now time.Time, capWait time.Duration) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		if int64(secs) >= int64(capWait/time.Second) {
			return capWait
		}
		return time.Duration(secs) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		d := at.Sub(now)
		if d <= 0 {
			return 0
		}
		return min(d, capWait)
	}
	return 0
}
