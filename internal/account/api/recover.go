package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
)

var ErrSignInUnavailable = errors.New("the sign-in is temporarily unavailable: its last refresh was interrupted, so it is kept and terma will try to renew it again; `terma setup` signs in anew")

const (
	maxRenewalPause = 5 * time.Minute
	maxServerPause  = time.Hour
)

type renewalPause struct {
	until time.Time
	wait  time.Duration
	cause string
}

var renewalPauses = struct {
	sync.Mutex
	of map[string]renewalPause
}{of: map[string]renewalPause{}}

func (c *Client) recoverSignIn(ctx context.Context, tx *auth.Tx, current *auth.Credential) error {
	if c.adoptStored(tx, current) {
		return nil
	}
	current, err := c.markInDoubt(tx, current, spentLongAgo)
	if err != nil {
		return c.pauseRenewal(current.RefreshToken, err)
	}
	if err := ctx.Err(); err != nil {
		return unavailable(err.Error())
	}
	resp, err := c.postToken(ctx, nil, nil, recoverPath, tokenRequest{GrantType: "refresh_token", RefreshToken: current.RefreshToken})
	if err == nil {
		c.resumeRenewal(current.RefreshToken)
		return c.keepRotation(tx, current, c.credentialFrom(resp))
	}
	if apiErr, ok := errors.AsType[*Error](err); ok && (apiErr.SessionEnded() || apiErr.RefreshReplaced()) {
		if apiErr.RefreshReplaced() && c.adoptStored(tx, current) {
			return nil
		}
		c.resumeRenewal(current.RefreshToken)
		return c.endSignIn(tx, current)
	}
	if c.adoptStored(tx, current) {
		return nil
	}
	return c.pauseRenewal(current.RefreshToken, err)
}

func (c *Client) adoptStored(tx *auth.Tx, current *auth.Credential) bool {
	if tx == nil {
		return false
	}
	stored, err := tx.Load(c.profile)
	if err != nil || stored.SessionID != current.SessionID || stored.RefreshToken == current.RefreshToken {
		return false
	}
	c.resumeRenewal(current.RefreshToken)
	c.replace(stored)
	return true
}

func (c *Client) endSignIn(tx *auth.Tx, current *auth.Credential) error {
	c.refuse(current.RefreshToken)
	if tx != nil {
		_ = tx.DeleteIf(c.profile, current.RefreshToken)
	}
	return errSessionExpired
}

func (c *Client) pauseRenewal(refreshToken string, err error) error {
	cause := err.Error()
	if apiErr, ok := errors.AsType[*Error](err); ok {
		cause = fmt.Sprintf("HTTP %d: %s", apiErr.StatusCode, apiErr.Error())
	}
	renewalPauses.Lock()
	defer renewalPauses.Unlock()
	key := c.pauseKey(refreshToken)
	backoff := min(2*min(renewalPauses.of[key].wait, maxRenewalPause), maxRenewalPause)
	wait := max(cmp.Or(backoff, defaultRetryAfter), retryAfterOf(err))
	renewalPauses.of[key] = renewalPause{until: time.Now().Round(0).Add(wait), wait: wait, cause: cause}
	return unavailable(cause)
}

func (c *Client) renewalPaused(refreshToken string) error {
	renewalPauses.Lock()
	defer renewalPauses.Unlock()
	p := renewalPauses.of[c.pauseKey(refreshToken)]
	if left := time.Until(p.until); left <= 0 || left > p.wait {
		return nil
	}
	return unavailable(p.cause)
}

func (c *Client) resumeRenewal(refreshToken string) {
	renewalPauses.Lock()
	defer renewalPauses.Unlock()
	delete(renewalPauses.of, c.pauseKey(refreshToken))
}

func (c *Client) pauseKey(refreshToken string) string {
	return c.dir + "\x00" + c.profile + "\x00" + TokenSHA256(refreshToken)
}

func unavailable(cause string) error {
	return fmt.Errorf("%w (%s)", ErrSignInUnavailable, cause)
}
