package history

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/url"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	offlineFastRetries   = 4
	offlineFastBase      = time.Second
	offlineSustainedBase = 15 * time.Second
	offlineSustainedMax  = 5 * time.Minute
	shortRetryAttempts   = 3
)

type holdingsFailure int

const (
	holdingsFailFast holdingsFailure = iota
	holdingsOffline
	holdingsThrottled
	holdingsShortRetry
)

func classifyHoldingsError(err error) (holdingsFailure, int) {
	if errors.Is(err, api.ErrCaptivePortal) || errors.Is(err, api.ErrRedirectRefused) {
		return holdingsOffline, 0
	}
	if apiErr, ok := errors.AsType[*api.Error](err); ok {
		switch apiErr.StatusCode {
		case http.StatusNetworkAuthenticationRequired:
			return holdingsOffline, apiErr.StatusCode
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			return holdingsThrottled, apiErr.StatusCode
		case http.StatusRequestTimeout, http.StatusBadGateway, http.StatusGatewayTimeout:
			return holdingsShortRetry, apiErr.StatusCode
		}
		return holdingsFailFast, apiErr.StatusCode
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		return holdingsOffline, 0
	}
	if isNetworkError(err) {
		return holdingsOffline, 0
	}
	return holdingsFailFast, 0
}

type offlineTracker struct {
	limit    time.Duration
	infinite bool
	elapsed  time.Duration
	attempt  int
	rand     func() float64
}

func (o *offlineTracker) next() (time.Duration, bool) {
	bounded := !o.infinite && o.limit >= 0
	if bounded && o.elapsed >= o.limit {
		return 0, false
	}
	var base time.Duration
	if o.attempt < offlineFastRetries {
		base = offlineFastBase << o.attempt
	} else {
		if !o.infinite && o.limit < 0 {
			return 0, false
		}
		base = min(offlineSustainedBase<<min(o.attempt-offlineFastRetries, 5), offlineSustainedMax)
	}
	o.attempt++
	wait := positiveJitter(base, throttleJitterPct, o.rand)
	if bounded {
		wait = min(wait, o.limit-o.elapsed)
	}
	o.elapsed += wait
	return wait, true
}

func (c *APIHoldingsChecker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *APIHoldingsChecker) randFn() func() float64 {
	if c.Rand != nil {
		return c.Rand
	}
	return rand.Float64
}

func (c *APIHoldingsChecker) sleepFn(client *api.Client) func(context.Context, time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep
	}
	return func(ctx context.Context, d time.Duration) error {
		return sleepWallAware(ctx, d, c.now, client.CloseIdleConnections)
	}
}

func (c *APIHoldingsChecker) doHoldingsCall(ctx context.Context, client *api.Client, gate *pauseGate, call func(context.Context) error) error {
	throttle := newThrottleTrackerFor(c.Rand, c.InfiniteThrottle)
	limit := c.OfflineWait
	if limit == 0 && !c.OfflineWaitSet {
		limit = -1
	}
	offline := &offlineTracker{limit: limit, infinite: c.InfiniteOffline, rand: c.randFn()}
	short := 0
	sleep := c.sleepFn(client)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		gateWaited := false
		if err := gate.waitNow(ctx, c.now, func(ctx context.Context, d time.Duration) error {
			gateWaited = true
			return c.Keepalive.sleep(ctx, d, RetryPhaseHoldings, 0, sleep)
		}); err != nil {
			return err
		}
		if gateWaited {
			if err := c.recheck(ctx); err != nil {
				return err
			}
		}
		var err error
		c.Keepalive.runInFlight(ctx, RetryPhaseHoldings, func() { err = call(ctx) })
		if err == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		kind, status := classifyHoldingsError(err)
		wait, hold, ok := c.holdingsBackoff(kind, err, throttle, offline, &short)
		if !ok {
			return err
		}
		if c.DeferRetry != nil {
			if kind == holdingsThrottled {
				return c.DeferRetry(PauseStateThrottled, wait)
			}
			if kind == holdingsOffline && offline.attempt > offlineFastRetries {
				return c.DeferRetry(PauseStateOffline, wait)
			}
		}
		if kind == holdingsOffline {
			client.CloseIdleConnections()
		}
		resumeAt := c.now().Add(wait)
		if hold {
			gate.hold(resumeAt)
		}
		if err := c.Keepalive.sleep(ctx, wait, RetryPhaseHoldings, status, sleep); err != nil {
			return err
		}
		if hold {
			gate.passed(resumeAt)
		}
		if err := c.recheck(ctx); err != nil {
			return err
		}
	}
}

func (c *APIHoldingsChecker) holdingsBackoff(kind holdingsFailure, err error, throttle *throttleTracker, offline *offlineTracker, short *int) (time.Duration, bool, bool) {
	switch kind {
	case holdingsOffline:
		w, ok := offline.next()
		return w, true, ok
	case holdingsThrottled:
		apiErr, _ := errors.AsType[*api.Error](err)
		after := apiErr.RetryAfter
		if c.InfiniteThrottle && apiErr.RetryAfterHeader != "" {
			after = parseRetryAfter(apiErr.RetryAfterHeader, c.now(), retryAfterCeiling)
		}
		w, ok := throttle.next(after)
		return w, true, ok
	case holdingsShortRetry:
		if *short >= shortRetryAttempts {
			return 0, false, false
		}
		w := offlineFastBase << *short
		*short++
		return w, false, true
	}
	return 0, false, false
}

type holdingsRecheckKey struct{}

func withHoldingsRecheck(ctx context.Context, fn func(context.Context) error) context.Context {
	return context.WithValue(ctx, holdingsRecheckKey{}, fn)
}

func (c *APIHoldingsChecker) recheck(ctx context.Context) error {
	if fn, ok := ctx.Value(holdingsRecheckKey{}).(func(context.Context) error); ok && fn != nil {
		if err := fn(ctx); err != nil {
			return err
		}
	}
	if c.Recheck != nil {
		return c.Recheck(ctx)
	}
	return nil
}

type holdingsRecheckStop struct {
	skipReason string
	reason     string
}

func (e *holdingsRecheckStop) Error() string { return e.reason }

func holdingsRouteRecheck(opts Options, freshState routing.State, enrollmentID string) func(context.Context) error {
	return func(context.Context) error {
		now := opts.Now()
		checkState, _, skip, reason, ok, fatal := recheckRouteProject(opts, enrollmentID, now)
		if fatal != nil {
			return fatal
		}
		if !ok {
			return &holdingsRecheckStop{skipReason: skip, reason: reason}
		}
		if checkState.StateID != freshState.StateID || checkState.ConsentGeneration != freshState.ConsentGeneration {
			return &holdingsRecheckStop{skipReason: SkipDeselected, reason: "project selections changed during the holdings check; re-run to apply"}
		}
		if !routingPoliciesMatch(freshState, checkState, now) {
			return &holdingsRecheckStop{skipReason: SkipPolicyChanged, reason: "routing or content policy changed during the holdings check; re-run to apply updated policy"}
		}
		return nil
	}
}
