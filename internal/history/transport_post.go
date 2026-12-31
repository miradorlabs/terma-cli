package history

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const credentialMaxAge = 2 * time.Minute

var errNoRedirect = errors.New("OTLP ingest does not redirect")

type credentialRetryError struct {
	Err error
}

func (e *credentialRetryError) Error() string { return e.Err.Error() }
func (e *credentialRetryError) Unwrap() error { return e.Err }

func credentialStale(credAt, now instant) bool {
	return -remainingUntil(credAt, now) > credentialMaxAge
}

func fallbackKey(req SendRequest) string {
	return req.Endpoint + "\x00" + req.signalPath()
}

func (t *Transport) pathFor(req SendRequest) string {
	path := req.signalPath()
	if _, ok := t.fallbackLegacy.Load(fallbackKey(req)); ok {
		return legacyPath(path)
	}
	return path
}

func inspectSuccess(status int, respBody []byte) error {
	if len(respBody) > maxResponseBytes {
		return fmt.Errorf("ingest HTTP %d response exceeded %d bytes", status, maxResponseBytes)
	}
	rejected, errMsg, parseErr := relay.ParsePartialSuccess(respBody)
	if parseErr != nil {
		return fmt.Errorf("invalid OTLP response on HTTP %d: %w", status, parseErr)
	}
	if rejected > 0 {
		reason := fmt.Sprintf("gateway rejected %d record(s)", rejected)
		if errMsg != "" {
			reason += ": " + api.PlainWords(errMsg)
		}
		return &PermanentError{Status: status, Rejected: rejected, Reason: reason}
	}
	return nil
}

func (t *Transport) responseError(ctx context.Context, req SendRequest, status int, respBody []byte, reason, bearer string, nameProject bool) error {
	if nameProject && reason == sendas.ReasonSignInRetired {
		if t.SignIn != nil {
			t.SignIn.Retired(bearer)
		}
		if req.FailOnSignInLost && req.CheckSignInLost != nil {
			if confirmed := req.CheckSignInLost(ctx, req.Account); confirmed != nil {
				return confirmed
			}
			return &RouteError{Status: status, Reason: formatHTTPFailure(status, respBody)}
		}
		return &SignInRetiredError{Detail: fmt.Sprintf("HTTP %d %s: sign-in retired", status, reason)}
	}
	if status == http.StatusForbidden && nameProject && reason == reasonOrgNotAccessible {
		return &OrgAccessLostError{Detail: fmt.Sprintf("HTTP 403 %s: your account no longer has access", reason)}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return &RouteError{Status: status, Reason: formatHTTPFailure(status, respBody)}
	}
	return &PermanentError{Status: status, Reason: formatHTTPFailure(status, respBody)}
}

func (t *Transport) credential(ctx context.Context, req SendRequest) (bearer string, nameProject bool, err error) {
	if req.ServerKey != "" {
		return req.ServerKey, false, nil
	}
	if t.SignIn == nil || req.Account == "" {
		if req.FailOnSignInLost {
			return "", false, &SignInLostError{Err: fmt.Errorf("%w: no sign-in available for this account", auth.ErrNotLoggedIn)}
		}
		return "", false, &TransientError{Err: errors.New("no sign-in available for this account")}
	}
	tok, err := t.SignIn.Token(ctx, req.Account)
	if err != nil {
		if req.FailOnSignInLost {
			if fatal := signInGoneError(err); fatal != nil {
				return "", false, fatal
			}
		}
		wrapped := fmt.Errorf("read sign-in token: %w", err)
		if ctx.Err() == nil && credentialRetryable(err) {
			return "", false, &credentialRetryError{Err: wrapped}
		}
		return "", false, &TransientError{Err: wrapped}
	}
	if tok == "" {
		if req.CheckSignInLost != nil {
			if fatal := req.CheckSignInLost(ctx, req.Account); fatal != nil {
				if req.FailOnSignInLost {
					return "", false, fatal
				}
				if _, ok := errors.AsType[*AccountChangedError](fatal); ok {
					return "", false, fatal
				}
			}
		}
		return "", false, &TransientError{Err: errors.New("no active sign-in token for this account")}
	}
	return tok, true, nil
}

func credentialRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, auth.ErrNotLoggedIn) || errors.Is(err, auth.ErrSignInRetired) || errors.Is(err, auth.ErrTokensUnreadable) || secret.IsUnavailable(err) {
		return false
	}
	for _, fatal := range []bool{
		isType[*SignInRetiredError](err),
		isType[*SignInLostError](err),
		isType[*AccountChangedError](err),
	} {
		if fatal {
			return false
		}
	}
	if api.RenewalRetryable(err) || errors.Is(err, api.ErrCaptivePortal) || errors.Is(err, api.ErrRedirectRefused) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if apiErr, ok := errors.AsType[*api.Error](err); ok {
		return apiErr.StatusCode >= 500 || fromNetwork(apiErr.StatusCode, apiErr.WebPage)
	}
	return isNetworkError(err)
}

func isType[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

func isNetworkError(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, errNoRedirect) {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) {
		return true
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return true
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Timeout() || isNetworkError(urlErr.Err)
	}
	if netErr, ok := errors.AsType[net.Error](err); ok {
		return netErr.Timeout()
	}
	return false
}

type postResult struct {
	status      int
	body        []byte
	retryAfter  string
	contentType string
}

func (r postResult) captivePortal() bool {
	return fromNetwork(r.status, sendas.IsWebPage(r.contentType, r.body))
}

func fromNetwork(status int, webPage bool) bool {
	switch status {
	case http.StatusNetworkAuthenticationRequired:
		return true
	case http.StatusRequestTimeout, http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
		return false
	}
	return webPage && status < 500
}

func (t *Transport) postOnce(ctx context.Context, client *http.Client, req SendRequest, body []byte, gzipped bool, path, bearer string, nameProject bool) (postResult, error) {
	target := strings.TrimRight(req.Endpoint, "/") + path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, nil)
	if err != nil {
		return postResult{}, err
	}
	t.attachBody(ctx, httpReq, body)
	httpReq.Header.Set("Content-Type", "application/x-protobuf")
	if gzipped {
		httpReq.Header.Set("Content-Encoding", "gzip")
	}
	httpReq.Header.Set("Authorization", "Bearer "+bearer)
	httpReq.Header.Set("User-Agent", "terma-history/"+t.Version)
	if nameProject && req.ProjectID != "" {
		httpReq.Header.Set(sendas.ProjectHeader, req.ProjectID)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return postResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if readErr != nil {
		return postResult{}, fmt.Errorf("read response body: %w", readErr)
	}
	return postResult{
		status:      resp.StatusCode,
		body:        respBody,
		retryAfter:  resp.Header.Get("Retry-After"),
		contentType: resp.Header.Get("Content-Type"),
	}, nil
}

func formatHTTPFailure(status int, body []byte) string {
	reason := sendas.Reason(body)
	if refusal := api.Refusal(reason); refusal != "" {
		return fmt.Sprintf("HTTP %d %s: %s", status, reason, refusal)
	}
	detail := api.PlainWords(strings.TrimSpace(string(body)))
	if len(detail) > 200 {
		detail = detail[:200] + "..."
	}
	if detail == "" {
		return fmt.Sprintf("HTTP %d %s", status, http.StatusText(status))
	}
	return fmt.Sprintf("HTTP %d: %s", status, detail)
}
