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
	if err := c.renewalPaused(current.RefreshToken); err != nil {
		return err
	}
	first := current.RefreshInDoubtSince
	started := time.Now()
	done, err := c.holdRotation(tx, current.RefreshToken)
	if err != nil {
		return err
	}
	rotationsActive.Add(1)
	defer rotationsActive.Add(-1)
	defer done()
	clean := first.IsZero()
	startedInDoubt := !clean
	if clean {
		first = started.Round(0)
	}
	superseded := false
	if err := ctx.Err(); err != nil {
		return c.settle(tx, current, clean, err)
	}
	exchange := context.WithoutCancel(ctx)
	recoverSignIn := func() error {
		attempt, cancel := context.WithDeadline(exchange, started.Add(refreshAttemptBudget))
		defer cancel()
		return c.recoverSignIn(attempt, tx, current)
	}
	for {
		if !clean && !withinBudget(started, first, startedInDoubt, 0) {
			return recoverSignIn()
		}
		var markErr error
		var marked atomic.Bool
		onConnect := func() {
			if markErr == nil && !marked.Load() {
				current, markErr = c.markInDoubt(tx, current, first)
				marked.Store(markErr == nil)
			}
		}
		mayBeSent := func() bool { return marked.Load() && withinBudget(started, first, startedInDoubt, 0) }
		deadline := started.Add(refreshAttemptBudget)
		if budgetEnd := first.Add(refreshAttemptBudget); budgetEnd.Before(deadline) {
			deadline = budgetEnd
		}
		attempt, cancel := context.WithDeadline(exchange, deadline)
		resp, err := c.postToken(attempt, onConnect, mayBeSent, tokenPath, tokenRequest{GrantType: "refresh_token", RefreshToken: current.RefreshToken})
		cancel()
		if markErr != nil {
			return markErr
		}
		switch kind, wait := classifyRefresh(err); kind {
		case refreshRotated:
			c.resumeRenewal(current.RefreshToken)
			return c.keepRotation(tx, current, c.credentialFrom(resp))
		case refreshRetired:
			c.retireHeld()
			if tx != nil {
				_ = tx.MarkRetired(c.profile, current.SessionID)
			}
			return c.settle(tx, current, clean, err)
		case refreshOver:
			if apiErr, ok := errors.AsType[*Error](err); ok && apiErr.RefreshReplaced() && c.adoptStored(tx, current) {
				return nil
			}
			c.resumeRenewal(current.RefreshToken)
			_ = c.endSignIn(tx, current)
			return fmt.Errorf("%w: session expired, run `terma setup`", err)
		case refreshSuperseded:
			clean = false
			if c.adoptStored(tx, current) {
				return nil
			}
			if superseded {
				return c.pauseRenewal(current.RefreshToken, err)
			}
			superseded = true
			if wait == 0 {
				continue
			}
			fallthrough
		case refreshInDoubt, refreshUnspent:
			if kind == refreshUnspent {
				if !clean && errors.Is(err, errPastBudget) {
					return recoverSignIn()
				}
				if clean || !retryable(err) {
					if retryAfterOf(err) > 0 {
						_ = c.pauseRenewal(current.RefreshToken, err)
					}
					return c.settle(tx, current, clean, err)
				}
				wait = cmp.Or(retryAfterOf(err), defaultRetryAfter)
			}
			clean = false
			delay, ok := retryWait(started, first, startedInDoubt, wait)
			if after := retryAfterOf(err); after > 0 && (!ok || delay < after) {
				if _, markErr := c.markInDoubt(tx, current, spentLongAgo); markErr != nil {
					return c.pauseRenewal(current.RefreshToken, errors.Join(err, markErr))
				}
				return c.pauseRenewal(current.RefreshToken, err)
			}
			if !ok {
				return recoverSignIn()
			}
			if startedInDoubt {
				return c.pauseRenewal(current.RefreshToken, err)
			}
			time.Sleep(delay)
		}
	}
}

func budgetSkewTolerance(startedInDoubt bool) time.Duration {
	if startedInDoubt {
		return 0
	}
	return refreshAttemptBudget / 10
}

func withinBudget(started, first time.Time, startedInDoubt bool, wait time.Duration) bool {
	attemptElapsed := time.Since(started)
	wallElapsed := time.Since(first)
	if attemptElapsed < 0 || wallElapsed < -budgetSkewTolerance(startedInDoubt) {
		return false
	}
	return max(attemptElapsed, wallElapsed)+wait <= refreshAttemptBudget
}

func retryWait(started, first time.Time, startedInDoubt bool, wait time.Duration) (time.Duration, bool) {
	margin := refreshAttemptBudget / 10
	attemptElapsed := time.Since(started)
	wallElapsed := time.Since(first)
	if attemptElapsed < 0 || wallElapsed < -budgetSkewTolerance(startedInDoubt) {
		return 0, false
	}
	left := refreshAttemptBudget - margin - max(attemptElapsed, wallElapsed)
	if left <= 0 {
		return 0, false
	}
	return min(wait, left), true
}

func RenewalRetryable(err error) bool {
	return errors.Is(err, ErrSignInUnavailable) || retryable(err)
}

func retryable(err error) bool {
	apiErr, isAPI := errors.AsType[*Error](err)
	return notSent(err) || isBare401(err) || isAPI && apiErr.StatusCode == http.StatusTooManyRequests
}

func retryAfterOf(err error) time.Duration {
	if bare, ok := errors.AsType[bare401Error](err); ok {
		err = bare.apiErr
	}
	if apiErr, ok := errors.AsType[*Error](err); ok {
		return min(max(apiErr.RetryAfter, retryAfter(apiErr.RetryAfterHeader)), maxServerPause)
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
		return refreshSuperseded, retryAfterOf(err)
	case isAPI && (apiErr.StatusCode >= 500 || apiErr.StatusCode == http.StatusRequestTimeout):
		return refreshInDoubt, cmp.Or(retryAfterOf(err), defaultRetryAfter)
	case errors.Is(err, errPastBudget):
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
	if current.RefreshInDoubtSince.Equal(since) {
		return current, nil
	}
	marked := *current
	marked.RefreshInDoubtSince = since
	if tx == nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.credential == current {
			c.credential = &marked
		}
		return &marked, nil
	}
	if err := tx.MarkRefreshInDoubt(c.profile, current.SessionID, current.RefreshToken, since); err != nil {
		if since.IsZero() {
			return current, fmt.Errorf("clear the in-doubt record of this refresh: %w", err)
		}
		return current, fmt.Errorf("record the refresh before sending it: %w", err)
	}
	return &marked, nil
}

func isBare401(err error) bool {
	_, ok := errors.AsType[bare401Error](err)
	return ok
}
