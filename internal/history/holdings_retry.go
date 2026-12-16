package history

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
)

const shortRetryAttempts = 3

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

func (c *APIHoldingsChecker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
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
	offline := newOfflineTracker(c.OfflineWait, c.OfflineWaitSet, c.InfiniteOffline, c.Rand)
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
		started := instantOf(c.now())
		c.Keepalive.runInFlight(ctx, RetryPhaseHoldings, func() { err = call(ctx) })
		if err == nil {
			if c.Retry != nil {
				c.Retry.Recovered()
			}
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		kind, status := classifyHoldingsError(err)
		if kind == holdingsOffline {
			offline.accountAttempt(started, instantOf(c.now()), c.Retry)
		} else {
			if c.Retry != nil && status != 0 {
				c.Retry.Recovered()
			}
			offline = newOfflineTracker(c.OfflineWait, c.OfflineWaitSet, c.InfiniteOffline, c.Rand)
		}
		wait, hold, ok := c.holdingsBackoff(kind, err, throttle, &offline, &short)
		if !ok {
			return err
		}
		resumeAt := c.now().Add(wait)
		if hold {
			gate.hold(resumeAt)
		}
		if c.Retry != nil {
			if kind == holdingsThrottled {
				if err := c.Retry.DeferRetry(PauseStateThrottled, wait); err != nil {
					return err
				}
			}
			if kind == holdingsOffline && offline.attempt > offline.fastRetries {
				return c.Retry.DeferRetry(PauseStateOffline, wait)
			}
		}
		sustained := kind == holdingsOffline && offline.infinite && offline.attempt > offline.fastRetries || kind == holdingsThrottled && throttle.deferWait(wait)
		if sustained && deferProjectWait(ctx, wait, RetryPhaseHoldings, status) {
			return err
		}
		if kind == holdingsOffline {
			client.CloseIdleConnections()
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

func (c *APIHoldingsChecker) recheck(ctx context.Context) error {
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

func holdingsRouteRecheck(opts Options, enrollmentID string) func(context.Context) error {
	return func(context.Context) error {
		now := opts.Now()
		checkState, current, skip, reason, ok, fatal := recheckRouteProject(opts, enrollmentID, now)
		if fatal != nil {
			return fatal
		}
		if !ok {
			return &holdingsRecheckStop{skipReason: skip, reason: reason}
		}
		if opts.reviewAuthority != nil && !opts.reviewAuthority(checkState, current) || !routingPoliciesMatch(opts.State, checkState, now) {
			return &holdingsRecheckStop{skipReason: SkipPolicyChanged, reason: "routing or content policy changed during the holdings check; re-run to apply updated policy"}
		}
		return nil
	}
}
