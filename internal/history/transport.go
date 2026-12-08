package history

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	TargetBytesPerSec     = 8 << 20
	gzipMinBytes          = 1 << 10
	defaultRequestTimeout = 60 * time.Second
	defaultInitialBackoff = time.Second
	defaultMaxBackoff     = 60 * time.Second
	defaultMaxRetryAfter  = 5 * time.Minute
	defaultMaxRetries     = 5
	maxResponseBytes      = 64 << 10
	otlpLogsPath          = "/v1/historical/logs"
	otlpTracesPath        = "/v1/historical/traces"
)

type PermanentError struct {
	Status   int
	Rejected int64
	Reason   string
}

func (e *PermanentError) Error() string { return e.Reason }

type OrgAccessLostError struct {
	Detail string
}

func (e *OrgAccessLostError) Error() string {
	if e.Detail == "" {
		return "organization is no longer accessible (ORG_NOT_ACCESSIBLE)"
	}
	return e.Detail
}

type SignInRetiredError struct {
	Detail string
}

func (e *SignInRetiredError) Error() string {
	if e.Detail == "" {
		return "sign-in is retired (SIGN_IN_RETIRED); run `terma setup`"
	}
	return e.Detail
}

type SignInLostError struct {
	Err error
}

func (e *SignInLostError) Error() string {
	if e.Err == nil {
		return auth.ErrNotLoggedIn.Error()
	}
	return e.Err.Error()
}

func (e *SignInLostError) Unwrap() error { return e.Err }

func signInGoneError(err error) error {
	if errors.Is(err, auth.ErrSignInRetired) {
		return &SignInRetiredError{Detail: err.Error()}
	}
	if errors.Is(err, auth.ErrNotLoggedIn) {
		return &SignInLostError{Err: err}
	}
	return nil
}

type RouteError struct {
	Status int
	Reason string
}

func (e *RouteError) Error() string { return e.Reason }

type TransientError struct {
	Err    error
	strike bool
}

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

type SendRequest struct {
	Endpoint         string
	Path             string
	ProjectID        string
	Account          string
	ServerKey        string
	Body             []byte
	BeforeAttempt    func(ctx context.Context) error
	FailOnSignInLost bool
	CheckSignInLost  func(ctx context.Context, account string) error
}

func (r SendRequest) signalPath() string {
	if r.Path != "" {
		return r.Path
	}
	return otlpLogsPath
}

type Transport struct {
	Version        string
	HTTP           *http.Client
	SignIn         sendas.SignIn
	BytesPerSec    int64
	MaxRetries     int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	MaxRetryAfter  time.Duration
	Now            func() time.Time
	Sleep          func(context.Context, time.Duration) error
	Rand           func() float64
	Keepalive      *Keepalive
	Compress       bool
	fallbackLegacy atomic.Bool
}

func NewHTTPClient() *http.Client {
	var tr http.RoundTripper
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	}
	return &http.Client{
		Timeout:   defaultRequestTimeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return fmt.Errorf("refusing redirect to %s: OTLP ingest does not redirect", req.URL.Redacted())
		},
	}
}

func (t *Transport) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Transport) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if t.Sleep != nil {
		return t.Sleep(ctx, d)
	}
	return sleepContext(ctx, d)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (t *Transport) rate() int64 {
	if t.BytesPerSec > 0 {
		return t.BytesPerSec
	}
	return TargetBytesPerSec
}

func (t *Transport) paceDuration(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	return time.Duration(int64(n) * int64(time.Second) / t.rate())
}

func (p *RoutePacer) Send(ctx context.Context, req SendRequest) error {
	t := p.t
	client := t.HTTP
	if client == nil {
		client = NewHTTPClient()
		defer client.CloseIdleConnections()
	}
	maxRetries := cmp.Or(max(t.MaxRetries, 0), defaultMaxRetries)
	backoff := cmp.Or(max(t.InitialBackoff, 0), defaultInitialBackoff)
	maxBackoff := cmp.Or(max(t.MaxBackoff, 0), defaultMaxBackoff)
	maxRetryAfter := cmp.Or(max(t.MaxRetryAfter, 0), defaultMaxRetryAfter)
	throttle := newThrottleTracker(t.Rand)
	netRetries, consecutive401, hadNonStrikeRetry := 0, false, false
	body, gzipped := req.Body, false
	if t.Compress {
		body, gzipped = gzipBody(req.Body)
	}
	retryNetwork := func(final error, wait time.Duration, status int) error {
		if netRetries >= maxRetries {
			return final
		}
		netRetries++
		if err := t.Keepalive.sleep(ctx, max(backoff, wait), RetryPhaseUpload, status, t.sleep); err != nil {
			return err
		}
		backoff = min(backoff*2, maxBackoff)
		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		until, gateEpoch := p.gate.snapshot()
		if wait := until.Sub(t.now()); wait > 0 {
			if err := t.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		if req.BeforeAttempt != nil {
			if err := req.BeforeAttempt(ctx); err != nil {
				return err
			}
		}

		var bearer string
		var nameProject bool
		var err error
		t.Keepalive.runInFlight(ctx, RetryPhaseSignIn, func() { bearer, nameProject, err = t.credential(ctx, req) })
		if err != nil {
			return err
		}
		wait, reserved := p.reserve(len(req.Body))
		if reserved.gated || reserved.epoch != gateEpoch {
			p.release(reserved)
			continue
		}
		if wait > 0 {
			if err := t.sleep(ctx, wait); err != nil {
				p.release(reserved)
				return err
			}
		}
		if until, epoch := p.gate.snapshot(); until.After(t.now()) || epoch != gateEpoch {
			p.release(reserved)
			continue
		}

		path := req.signalPath()
		if t.fallbackLegacy.Load() {
			path = legacyPath(path)
		}
		var status int
		var respBody []byte
		var retryAfterVal string
		var doErr error
		t.Keepalive.runInFlight(ctx, RetryPhaseUpload, func() {
			status, respBody, retryAfterVal, doErr = t.postOnce(ctx, client, req, body, gzipped, path, bearer, nameProject)
		})

		if doErr != nil {
			if errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ctx.Err()
			}
			hadNonStrikeRetry = true
			if err := retryNetwork(&TransientError{Err: fmt.Errorf("post %s: %w", path, doErr)}, 0, 0); err != nil {
				return err
			}
			continue
		}
		if status != http.StatusUnauthorized {
			consecutive401 = false
		}

		reason := sendas.Reason(respBody)
		switch classifyHTTPResponse(status, reason, path != legacyPath(path), nameProject && t.SignIn != nil, consecutive401) {
		case actionInspectSuccess:
			done, final := inspectSuccess(status, respBody)
			if done {
				return final
			}
			hadNonStrikeRetry = true
			if err := retryNetwork(&TransientError{Err: final}, 0, status); err != nil {
				return err
			}
		case actionFallbackLegacy:
			t.fallbackLegacy.Store(true)
			p.release(reserved)
		case actionRefreshAuth:
			consecutive401 = true
			t.Keepalive.runInFlight(ctx, RetryPhaseSignIn, func() { t.SignIn.Refused(ctx, bearer) })
		case actionRetryThrottle:
			hadNonStrikeRetry = true
			wait, ok := throttle.next(parseRetryAfter(retryAfterVal, t.now(), retryAfterCeiling))
			if !ok {
				p.gate.bump()
				return &TransientError{Err: fmt.Errorf("ingest returned HTTP %d and asked to wait %s, past the %s wait budget", status, wait.Round(time.Second), throttleWaitBudget)}
			}
			resumeAt := t.now().Add(wait)
			p.gate.hold(resumeAt)
			if err := t.Keepalive.sleep(ctx, wait, RetryPhaseUpload, status, t.sleep); err != nil {
				return err
			}
			p.gate.passed(resumeAt)
		case actionRetryNetwork:
			hadNonStrikeRetry = hadNonStrikeRetry || status == http.StatusNetworkAuthenticationRequired
			final := &TransientError{Err: fmt.Errorf("ingest returned HTTP %d after %d attempts", status, netRetries+1), strike: !hadNonStrikeRetry}
			if err := retryNetwork(final, parseRetryAfter(retryAfterVal, t.now(), maxRetryAfter), status); err != nil {
				return err
			}
		default:
			return t.responseError(ctx, req, status, respBody, reason, bearer, nameProject)
		}
	}
}

func inspectSuccess(status int, respBody []byte) (bool, error) {
	if len(respBody) > maxResponseBytes {
		return false, fmt.Errorf("ingest HTTP %d response exceeded %d bytes", status, maxResponseBytes)
	}
	rejected, errMsg, parseErr := relay.ParsePartialSuccess(respBody)
	if parseErr != nil {
		return false, fmt.Errorf("invalid OTLP response on HTTP %d: %w", status, parseErr)
	}
	if rejected > 0 {
		reason := fmt.Sprintf("gateway rejected %d record(s)", rejected)
		if errMsg != "" {
			reason += ": " + errMsg
		}
		return true, &PermanentError{Status: status, Rejected: rejected, Reason: reason}
	}
	return true, nil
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
		return &OrgAccessLostError{Detail: fmt.Sprintf("HTTP 403 %s: organization not accessible", reason)}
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
		return "", false, &TransientError{Err: fmt.Errorf("read sign-in token: %w", err)}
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

func (t *Transport) postOnce(ctx context.Context, client *http.Client, req SendRequest, body []byte, gzipped bool, path, bearer string, nameProject bool) (int, []byte, string, error) {
	target := strings.TrimRight(req.Endpoint, "/") + path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, "", err
	}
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
		return 0, nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if readErr != nil {
		return 0, nil, "", fmt.Errorf("read response body: %w", readErr)
	}
	return resp.StatusCode, body, resp.Header.Get("Retry-After"), nil
}

func formatHTTPFailure(status int, body []byte) string {
	detail := strings.TrimSpace(string(body))
	if len(detail) > 200 {
		detail = detail[:200] + "..."
	}
	if detail == "" {
		return fmt.Sprintf("HTTP %d %s", status, http.StatusText(status))
	}
	return fmt.Sprintf("HTTP %d: %s", status, detail)
}
