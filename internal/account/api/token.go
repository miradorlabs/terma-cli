package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
)

const (
	tokenPath        = "/v1/auth/user/token"
	recoverPath      = "/v1/auth/user/token/recover"
	revokePath       = "/v1/auth/user/revoke"
	legacyRevokePath = "/v1/auth/cli/revoke"
)

const RefreshBudget = 50 * time.Second

var refreshAttemptBudget = RefreshBudget

var unsavedLockWait = 2 * time.Second

var defaultRetryAfter = 5 * time.Second

var updateCredential = func(tx *auth.Tx, profile string, cred *auth.Credential) error {
	return tx.Update(profile, cred)
}

var spentLongAgo = time.Unix(1, 0).UTC()

var errSessionExpired = fmt.Errorf("%w: session expired, run `terma setup`", auth.ErrNotLoggedIn)

type tokenRequest struct {
	GrantType      string `json:"grant_type"`
	Code           string `json:"code,omitempty"`
	CodeVerifier   string `json:"code_verifier,omitempty"`
	RedirectPort   *int   `json:"redirect_port,omitempty"`
	InstallationID string `json:"installation_id,omitempty"`
	RefreshToken   string `json:"refresh_token,omitempty"`
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	SessionID    string `json:"session_id"`
	FamilyID     string `json:"family_id"`
	User         struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	} `json:"user"`
}

func (c *Client) ExchangeCode(ctx context.Context, code, verifier string, port int) (*auth.Credential, error) {
	return c.exchangeCode(ctx, code, verifier, port)
}

func (c *Client) ExchangeDelegatedCode(ctx context.Context, code, verifier string) (*auth.Credential, error) {
	return c.exchangeCode(ctx, code, verifier, 0)
}

func (c *Client) exchangeCode(ctx context.Context, code, verifier string, port int) (*auth.Credential, error) {
	if c.installationID == "" {
		return nil, errors.New("signing in needs this installation's id")
	}
	resp, err := c.postToken(ctx, nil, nil, tokenPath, tokenRequest{
		GrantType:      "authorization_code",
		Code:           code,
		CodeVerifier:   verifier,
		RedirectPort:   &port,
		InstallationID: c.installationID,
	})
	if err != nil {
		if apiErr, ok := errors.AsType[*Error](err); ok && (apiErr.Superseded() || apiErr.StatusCode >= 500) {
			return nil, fmt.Errorf("the sign-in did not complete (%w): run `terma setup` again", err)
		}
		return nil, err
	}
	return c.credentialFrom(resp), nil
}

func (c *Client) credentialFrom(resp *tokenResponse) *auth.Credential {
	return &auth.Credential{
		AccessToken:  resp.AccessToken,
		RefreshToken: resp.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(resp.ExpiresIn) * time.Second),
		SessionID:    resp.SessionID,
		FamilyID:     resp.FamilyID,
		AuthURL:      c.authURL,
		UserEmail:    resp.User.Email,
		UserID:       resp.User.ID,
	}
}

func (c *Client) canRefresh() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.apiKey == "" && c.credential != nil && c.credential.RefreshToken != ""
}

func (c *Client) currentGen() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tokenGen
}

func (c *Client) refreshIfNeeded(ctx context.Context) error {
	c.mu.Lock()
	held, gen := c.credential, c.tokenGen
	pending := c.profile != "" && len(c.unsaved) > 0
	c.mu.Unlock()
	if !c.canRefresh() || !c.needsRenewal(held) {
		if pending {
			return c.saveUnsaved(ctx)
		}
		return nil
	}
	return c.refreshIfCurrent(ctx, gen, func(_, current *auth.Credential) bool { return c.needsRenewal(current) })
}

func (c *Client) needsRenewal(cred *auth.Credential) bool {
	c.mu.Lock()
	refused := c.refusedAccess
	c.mu.Unlock()
	return cred.Expired() || TokenSHA256(cred.AccessToken) == refused
}

func (c *Client) saveUnsaved(ctx context.Context) error {
	select {
	case c.refreshing <- struct{}{}:
		defer func() { <-c.refreshing }()
	default:
		return nil
	}
	c.mu.Lock()
	held, pending := c.credential, len(c.unsaved) > 0
	c.mu.Unlock()
	if !pending {
		return nil
	}
	retired := false
	lockCtx, cancel := context.WithTimeout(ctx, unsavedLockWait)
	defer cancel()
	_ = auth.Locked(lockCtx, c.dir, func(tx *auth.Tx) error {
		stored, err := tx.Load(c.profile)
		switch {
		case errors.Is(err, auth.ErrNotLoggedIn) || err == nil && stored.SessionID != held.SessionID:
			c.dropUnsaved()
			return nil
		case err != nil:
			return err
		case !stored.RetiredAt.IsZero():
			c.retireHeld()
			c.dropUnsaved()
			retired = true
			return nil
		case !c.spent(stored.RefreshToken):
			c.dropUnsaved()
			return nil
		}
		return c.save(tx, held, "")
	})
	if retired {
		return errRetired
	}
	return nil
}

func (c *Client) refreshIfCurrent(ctx context.Context, gen uint64, redeem redeemFunc) error {
	unlock, err := c.lockRefresh(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if c.currentGen() != gen {
		if c.retired() {
			return errRetired
		}
		if !c.needsRenewal(c.Credential()) {
			return nil
		}
	}
	return c.refresh(ctx, redeem)
}

func (c *Client) lockRefresh(ctx context.Context) (unlock func(), err error) {
	select {
	case c.refreshing <- struct{}{}:
		return func() { <-c.refreshing }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for another refresh in this process: %w", ctx.Err())
	}
}

func (c *Client) Refresh(ctx context.Context) error { return c.refreshIfNeeded(ctx) }

func (c *Client) RefreshRefused(ctx context.Context, refusedSHA256 string) error {
	if !c.canRefresh() {
		return auth.ErrNotLoggedIn
	}
	refused := strings.ToLower(refusedSHA256)
	c.noteRefused(refused)
	unlock, err := c.lockRefresh(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return c.refresh(ctx, func(_, current *auth.Credential) bool {
		return TokenSHA256(current.AccessToken) == refused || c.needsRenewal(current)
	})
}

func (c *Client) noteRefused(sha256Hex string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.credential != nil && TokenSHA256(c.credential.AccessToken) == sha256Hex {
		c.refusedAccess = sha256Hex
	}
}

func TokenSHA256(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type redeemFunc func(held, current *auth.Credential) bool

func (c *Client) refresh(ctx context.Context, redeem redeemFunc) error {
	c.mu.Lock()
	held := c.credential
	c.mu.Unlock()
	if held == nil || held.RefreshToken == "" {
		return auth.ErrNotLoggedIn
	}
	if !held.RetiredAt.IsZero() {
		return errRetired
	}
	if c.profile == "" {
		return c.redeem(ctx, held, held, redeem, nil)
	}
	return auth.Locked(ctx, c.dir, func(tx *auth.Tx) error {
		stored, err := tx.Load(c.profile)
		switch {
		case err == nil && stored.SessionID == held.SessionID:
		case err == nil || errors.Is(err, auth.ErrNotLoggedIn):
			c.dropUnsaved()
			return fmt.Errorf("%w: this machine signed out or in again since", auth.ErrNotLoggedIn)
		default:
			return err
		}
		if !stored.RetiredAt.IsZero() {
			c.retireHeld()
			c.dropUnsaved()
			return errRetired
		}
		if c.spent(stored.RefreshToken) {
			if err := c.save(tx, held, ""); err != nil {
				_ = tx.MarkRefreshInDoubt(c.profile, stored.SessionID, stored.RefreshToken, spentLongAgo)
				return fmt.Errorf("save the refreshed credential before refreshing it again: %w", err)
			}
			return c.redeem(ctx, held, held, redeem, tx)
		}
		c.dropUnsaved()
		if stored.RefreshToken != held.RefreshToken {
			c.resumeRenewal(held.RefreshToken)
		}
		if !samePair(stored, held) {
			c.replace(stored)
		}
		return c.redeem(ctx, held, stored, redeem, tx)
	})
}

func (c *Client) keepRotation(tx *auth.Tx, current, cred *auth.Credential) error {
	cred.SessionID = cmp.Or(cred.SessionID, current.SessionID)
	cred.FamilyID = cmp.Or(cred.FamilyID, current.FamilyID)
	cred.UserID = cmp.Or(cred.UserID, current.UserID)
	cred.UserEmail = cmp.Or(cred.UserEmail, current.UserEmail)
	cred.Label = current.Label
	c.replace(cred)
	if tx == nil {
		return nil
	}
	if err := c.save(tx, cred, current.RefreshToken); err != nil {
		return fmt.Errorf("persist refreshed credential: %w", err)
	}
	return nil
}

func (c *Client) save(tx *auth.Tx, cred *auth.Credential, spent string) error {
	err := updateCredential(tx, c.profile, cred)
	if err == nil {
		c.dropUnsaved()
		return nil
	}
	if spent != "" {
		c.mu.Lock()
		c.unsaved = append(c.unsaved, spent)
		c.mu.Unlock()
	}
	return err
}

func (c *Client) dropUnsaved() {
	c.mu.Lock()
	holds := c.holds
	c.unsaved, c.holds = nil, nil
	c.mu.Unlock()
	for _, release := range holds {
		release()
	}
}

func (c *Client) holdRotation(tx *auth.Tx, refreshToken string) (done func(), err error) {
	if tx == nil {
		return func() {}, nil
	}
	release, err := tx.HoldRotation(refreshToken)
	if errors.Is(err, auth.ErrRotationHeld) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("record the refresh before sending it: %w", err)
	}
	return func() {
		c.mu.Lock()
		keep := slices.Contains(c.unsaved, refreshToken)
		if keep {
			c.holds = append(c.holds, release)
		}
		c.mu.Unlock()
		if !keep {
			release()
		}
	}, nil
}

func (c *Client) refuse(refreshToken string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refused = refreshToken
}

func (c *Client) wasRefused(refreshToken string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused != "" && c.refused == refreshToken
}

func (c *Client) spent(refreshToken string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.unsaved, refreshToken)
}

func (c *Client) replace(cred *auth.Credential) {
	c.mu.Lock()
	if held := c.credential; held != nil && !held.RetiredAt.IsZero() && cred != nil &&
		cred.RetiredAt.IsZero() && cred.SessionID == held.SessionID {
		marked := *cred
		marked.RetiredAt = held.RetiredAt
		cred = &marked
	}
	c.credential = cred
	c.tokenGen++
	c.mu.Unlock()
}

func samePair(a, b *auth.Credential) bool {
	return a.AccessToken == b.AccessToken && a.RefreshToken == b.RefreshToken && a.ExpiresAt.Equal(b.ExpiresAt)
}
