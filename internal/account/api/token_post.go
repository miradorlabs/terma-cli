package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
)

var errPastBudget = errors.New("refresh not sent: the wall clock moved past its budget")

type notConnectedError struct{ error }

func (e notConnectedError) Unwrap() error { return e.error }

type bare401Error struct{ apiErr *Error }

func (e bare401Error) Error() string {
	return "the token endpoint answered 401 without the auth gateway's refusal: " + e.apiErr.Error()
}

func (c *Client) postToken(ctx context.Context, onConnect func(), mayBeSent func() bool, path string, body tokenRequest) (*tokenResponse, error) {
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) {
			connected.Store(true)
			if onConnect != nil {
				onConnect()
			}
		},
	})
	req, err := c.newRequest(ctx, authHost, http.MethodPost, path, nil, nil, body)
	if err != nil {
		return nil, err
	}
	req.Header.Del("Authorization")
	var guard sendGuard
	if mayBeSent != nil {
		guard.guardBody(req, mayBeSent)
	}
	resp, err := c.http.Do(req)
	if err != nil && ctx.Err() == nil {
		c.http.CloseIdleConnections()
	}
	switch {
	case err != nil && guard.heldBack.Load() && !guard.passed.Load():
		return nil, fmt.Errorf("%s %s: %w", http.MethodPost, path, errPastBudget)
	case err != nil && (!connected.Load() || mayBeSent != nil && !guard.passed.Load()):
		return nil, notConnectedError{fmt.Errorf("%s %s: %w", http.MethodPost, path, err)}
	case err != nil:
		return nil, fmt.Errorf("%s %s: %w", http.MethodPost, path, err)
	}
	defer resp.Body.Close()

	var out tokenResponse
	if err := markHost(decode(resp, &out), authHost); err != nil {
		apiErr, ok := errors.AsType[*Error](err)
		switch {
		case ok && apiErr.SignInRetired():
			return nil, fmt.Errorf("%w: %w: %w", auth.ErrSignInRetired, auth.ErrNotLoggedIn, apiErr)
		case !ok || !apiErr.Unauthenticated():
		case body.GrantType == "refresh_token" && apiErr.Code != "UNAUTHENTICATED" && !apiErr.SessionEnded() && !apiErr.RefreshReplaced():
			return nil, bare401Error{apiErr}
		default:
			return nil, fmt.Errorf("%w: %w", auth.ErrNotLoggedIn, apiErr)
		}
		return nil, err
	}
	if out.AccessToken == "" || out.RefreshToken == "" || out.SessionID == "" {
		return nil, errors.New("token endpoint returned an incomplete sign-in")
	}
	return &out, nil
}

type sendGuard struct{ heldBack, passed atomic.Bool }

func (g *sendGuard) guardBody(req *http.Request, mayBeSent func() bool) {
	getBody := req.GetBody
	req.GetBody = func() (io.ReadCloser, error) {
		rc, err := getBody()
		if err != nil {
			return nil, err
		}
		return &guardedBody{ReadCloser: rc, mayBeSent: mayBeSent, guard: g}, nil
	}
	req.Body, _ = req.GetBody()
}

type guardedBody struct {
	io.ReadCloser
	mayBeSent func() bool
	guard     *sendGuard
	asked, ok bool
}

func (b *guardedBody) Read(p []byte) (int, error) {
	if !b.asked {
		b.asked, b.ok = true, b.mayBeSent()
		if b.ok {
			b.guard.passed.Store(true)
		} else {
			b.guard.heldBack.Store(true)
		}
	}
	if !b.ok {
		return 0, errPastBudget
	}
	return b.ReadCloser.Read(p)
}
