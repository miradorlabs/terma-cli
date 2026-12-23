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

func (c *Client) redeem(ctx context.Context, held, current *auth.Credential, needed redeemFunc, tx *auth.Tx) error {
	if !needed(held, current) {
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
	budget := startBudget(current.RefreshInDoubtSince)
	done, err := c.holdRotation(tx, current.RefreshToken)
	if err != nil {
		return err
	}
	rotationsActive.Add(1)
	defer rotationsActive.Add(-1)
	defer done()
	clean, superseded := !budget.resumed, false
	if err := ctx.Err(); err != nil {
		return c.settle(tx, current, clean, err)
	}
	exchange := context.WithoutCancel(ctx)
	recoverSignIn := func() error {
		attempt, cancel := context.WithDeadline(exchange, budget.recoverDeadline())
		defer cancel()
		return c.recoverSignIn(attempt, tx, current)
	}
	for {
		if !clean && !budget.open() {
			return recoverSignIn()
		}
		marked, resp, err, markErr := c.sendRefresh(exchange, tx, current, budget)
		if markErr != nil {
			return markErr
		}
		current = marked
		after := retryAfterOf(err)
		switch classifyRefresh(err) {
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
			if after == 0 {
				continue
			}
		case refreshInDoubt:
			clean = false
		case refreshUnspent:
			if !clean && errors.Is(err, errPastBudget) {
				return recoverSignIn()
			}
			if clean || !retryable(err) {
				if after > 0 {
					_ = c.pauseRenewal(current.RefreshToken, err)
				}
				return c.settle(tx, current, clean, err)
			}
		}

		delay, ok := budget.retryWait(cmp.Or(after, defaultRetryAfter))
		if after > 0 && (!ok || delay < after) {
			if _, markErr := c.markInDoubt(tx, current, spentLongAgo); markErr != nil {
				err = errors.Join(err, markErr)
			}
			return c.pauseRenewal(current.RefreshToken, err)
		}
		if !ok {
			return recoverSignIn()
		}
		if budget.resumed {
			return c.pauseRenewal(current.RefreshToken, err)
		}
		time.Sleep(delay)
	}
}

func (c *Client) sendRefresh(ctx context.Context, tx *auth.Tx, current *auth.Credential, budget refreshBudget) (marked *auth.Credential, resp *tokenResponse, err, markErr error) {
	marked = current
	var onDisk atomic.Bool
	onConnect := func() {
		if markErr == nil && !onDisk.Load() {
			marked, markErr = c.markInDoubt(tx, current, budget.first)
			onDisk.Store(markErr == nil)
		}
	}
	mayBeSent := func() bool { return onDisk.Load() && budget.open() }
	ctx, cancel := context.WithDeadline(ctx, budget.sendDeadline())
	defer cancel()
	resp, err = c.postToken(ctx, onConnect, mayBeSent, tokenPath, tokenRequest{GrantType: "refresh_token", RefreshToken: current.RefreshToken})
	return marked, resp, err, markErr
}

type refreshBudget struct {
	started, first time.Time
	resumed        bool
}

func startBudget(inDoubtSince time.Time) refreshBudget {
	started := time.Now()
	if inDoubtSince.IsZero() {
		return refreshBudget{started: started, first: started.Round(0)}
	}
	return refreshBudget{started: started, first: inDoubtSince, resumed: true}
}

func (b refreshBudget) used() (used time.Duration, clockSane bool) {
	attempt, wall := time.Since(b.started), time.Since(b.first)
	backwardStep := refreshAttemptBudget / 10
	if b.resumed {
		backwardStep = 0
	}
	return max(attempt, wall), attempt >= 0 && wall >= -backwardStep
}

func (b refreshBudget) open() bool {
	used, clockSane := b.used()
	return clockSane && used <= refreshAttemptBudget
}

func (b refreshBudget) retryWait(wait time.Duration) (time.Duration, bool) {
	used, clockSane := b.used()
	left := refreshAttemptBudget - refreshAttemptBudget/10 - used
	if !clockSane || left <= 0 {
		return 0, false
	}
	return min(wait, left), true
}

func (b refreshBudget) sendDeadline() time.Time {
	deadline := b.recoverDeadline()
	if end := b.first.Add(refreshAttemptBudget); end.Before(deadline) {
		return end
	}
	return deadline
}

func (b refreshBudget) recoverDeadline() time.Time { return b.started.Add(refreshAttemptBudget) }

func RenewalRetryable(err error) bool {
	return errors.Is(err, ErrSignInUnavailable) || errors.Is(err, errPastBudget) || retryable(err)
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

func classifyRefresh(err error) int {
	apiErr, isAPI := errors.AsType[*Error](err)
	switch {
	case err == nil:
		return refreshRotated
	case errors.Is(err, auth.ErrSignInRetired):
		return refreshRetired
	case errors.Is(err, auth.ErrNotLoggedIn):
		return refreshOver
	case isAPI && apiErr.Superseded():
		return refreshSuperseded
	case isAPI && (apiErr.StatusCode >= 500 || apiErr.StatusCode == http.StatusRequestTimeout):
		return refreshInDoubt
	case errors.Is(err, errPastBudget):
		return refreshUnspent
	case isBare401(err):
		return refreshUnspent
	case !isAPI && !notSent(err):
		return refreshInDoubt
	default:
		return refreshUnspent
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
