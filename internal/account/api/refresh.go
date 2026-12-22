package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
)

var rotationsActive atomic.Int64

func RotationActive() bool { return rotationsActive.Load() > 0 }

func (c *Client) redeem(ctx context.Context, held, current *auth.Credential, redeem redeemFunc, tx *auth.Tx) error {
	if !redeem(held, current) {
		return nil
	}
	if !current.RetiredAt.IsZero() {
		return fmt.Errorf("%w: %w", auth.ErrSignInRetired, auth.ErrNotLoggedIn)
	}
	if c.wasRefused(current.RefreshToken) {
		if tx != nil {
			_ = tx.DeleteIf(c.profile, current.RefreshToken)
		}
		return errSessionExpired
	}
	done, err := c.holdRotation(tx, current.RefreshToken)
	if err != nil {
		return err
	}
	rotationsActive.Add(1)
	defer rotationsActive.Add(-1)
	defer done()
	first := current.RefreshInDoubtSince
	if !first.IsZero() && !withinGrace(first, 0) {
		return c.endSignIn(tx, current)
	}
	clean := first.IsZero()
	startedInDoubt := !clean
	started := time.Now()
	if clean {
		first = started.Round(0)
	}
	superseded := false
	if err := ctx.Err(); err != nil {
		return c.settle(tx, current, clean, err)
	}
	exchange := context.WithoutCancel(ctx)
	for {
		if !clean && !withinGrace(first, 0) {
			return c.endSignIn(tx, current)
		}
		var markErr error
		var marked atomic.Bool
		onConnect := func() {
			if markErr == nil && !marked.Load() {
				current, markErr = c.markInDoubt(tx, current, first)
				marked.Store(markErr == nil)
			}
		}
		mayBeSent := func() bool { return marked.Load() && withinGrace(first, 0) }
		deadline := started.Add(refreshAttemptBudget)
		if graceEnd := first.Add(refreshGraceWindow); graceEnd.Before(deadline) {
			deadline = graceEnd
		}
		attempt, cancel := context.WithDeadline(exchange, deadline)
		resp, err := c.postToken(attempt, onConnect, mayBeSent, tokenRequest{GrantType: "refresh_token", RefreshToken: current.RefreshToken})
		cancel()
		if markErr != nil {
			return markErr
		}
		switch kind, wait := classifyRefresh(err); kind {
		case refreshRotated:
			return c.keepRotation(tx, current, c.credentialFrom(resp))
		case refreshRetired:
			c.retireHeld()
			if tx != nil {
				_ = tx.MarkRetired(c.profile, current.SessionID)
			}
			return c.settle(tx, current, clean, err)
		case refreshOver:
			c.refuse(current.RefreshToken)
			if tx != nil {
				_ = tx.DeleteIf(c.profile, current.RefreshToken)
			}
			return fmt.Errorf("%w: session expired, run `terma setup`", err)
		case refreshSuperseded:
			clean = false
			if tx != nil {
				if stored, loadErr := tx.Load(c.profile); loadErr == nil && stored.SessionID == current.SessionID &&
					stored.RefreshToken != current.RefreshToken {
					c.replace(stored)
					return nil
				}
			}
			if !withinGrace(first, 0) {
				return c.endSignIn(tx, current)
			}
			if superseded {
				return err
			}
			superseded = true
		case refreshInDoubt:
			clean = false
			if startedInDoubt {
				if !withinGrace(first, retryMargin()) {
					return c.endSignIn(tx, current)
				}
				return err
			}
			wait, ok := retryWait(started, first, wait)
			if !ok {
				if !withinGrace(first, retryMargin()) {
					return c.endSignIn(tx, current)
				}
				return err
			}
			time.Sleep(wait)
		default:
			if !clean && errors.Is(err, errPastGrace) {
				return c.endSignIn(tx, current)
			}
			if !clean && !startedInDoubt && retryable(err) {
				if wait, ok := retryWait(started, first, cmp.Or(retryAfterOf(err), defaultRetryAfter)); ok {
					time.Sleep(wait)
					continue
				}
			}
			return c.settle(tx, current, clean, err)
		}
	}
}

func clockSkewTolerance() time.Duration {
	return min(time.Hour, refreshGraceWindow/2)
}

func withinGrace(first time.Time, wait time.Duration) bool {
	elapsed := time.Since(first)
	if elapsed < -clockSkewTolerance() {
		return false
	}
	return max(elapsed, 0)+wait <= refreshGraceWindow
}

func retryMargin() time.Duration {
	return min(refreshAttemptBudget, refreshGraceWindow) / 10
}

func retryWait(started, first time.Time, wait time.Duration) (time.Duration, bool) {
	margin := retryMargin()
	attemptElapsed := time.Since(started)
	graceElapsed := time.Since(first)
	if attemptElapsed < 0 || graceElapsed < -clockSkewTolerance() {
		return 0, false
	}
	left := min(refreshAttemptBudget-attemptElapsed, refreshGraceWindow-max(graceElapsed, 0)) - margin
	if left <= 0 {
		return 0, false
	}
	return min(wait, left), true
}

func retryable(err error) bool {
	apiErr, isAPI := errors.AsType[*Error](err)
	return notSent(err) || isBare401(err) || isAPI && apiErr.StatusCode == http.StatusTooManyRequests
}

func retryAfterOf(err error) time.Duration {
	if apiErr, ok := errors.AsType[*Error](err); ok {
		return apiErr.RetryAfter
	}
	return 0
}

const (
	refreshRotated = iota
	refreshOver
	refreshRetired
	refreshSuperseded
	refreshInDoubt
	refreshUnspent
)

func classifyRefresh(err error) (kind int, wait time.Duration) {
	apiErr, isAPI := errors.AsType[*Error](err)
	switch {
	case err == nil:
		return refreshRotated, 0
	case errors.Is(err, auth.ErrSignInRetired):
		return refreshRetired, 0
	case errors.Is(err, auth.ErrNotLoggedIn):
		return refreshOver, 0
	case isAPI && apiErr.Superseded():
		return refreshSuperseded, 0
	case isAPI && (apiErr.StatusCode >= 500 || apiErr.StatusCode == http.StatusRequestTimeout):
		return refreshInDoubt, cmp.Or(apiErr.RetryAfter, defaultRetryAfter)
	case errors.Is(err, errPastGrace):
		return refreshUnspent, 0
	case isBare401(err):
		return refreshUnspent, 0
	case !isAPI && !notSent(err):
		return refreshInDoubt, defaultRetryAfter
	default:
		return refreshUnspent, 0
	}
}

func (c *Client) settle(tx *auth.Tx, current *auth.Credential, clean bool, err error) error {
	if !clean {
		return err
	}
	if _, clearErr := c.markInDoubt(tx, current, time.Time{}); clearErr != nil {
		return fmt.Errorf("%w; %w", err, clearErr)
	}
	return err
}

func notSent(err error) bool {
	if _, ok := errors.AsType[notConnectedError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return true
	}
	opErr, ok := errors.AsType[*net.OpError](err)
	return ok && opErr.Op == "dial"
}

func (c *Client) markInDoubt(tx *auth.Tx, current *auth.Credential, since time.Time) (*auth.Credential, error) {
	if tx == nil || current.RefreshInDoubtSince.Equal(since) {
		return current, nil
	}
	if err := tx.MarkRefreshInDoubt(c.profile, current.SessionID, current.RefreshToken, since); err != nil {
		if since.IsZero() {
			return current, fmt.Errorf("clear the in-doubt record of this refresh: %w", err)
		}
		return current, fmt.Errorf("record the refresh before sending it: %w", err)
	}
	marked := *current
	marked.RefreshInDoubtSince = since
	return &marked, nil
}

func isBare401(err error) bool {
	_, ok := errors.AsType[bare401Error](err)
	return ok
}
