package history

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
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
	review           *reviewSend
	marker           string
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
	Version          string
	HTTP             *http.Client
	SignIn           sendas.SignIn
	BytesPerSec      int64
	WireBytesPerSec  int64
	MaxRetries       int
	InitialBackoff   time.Duration
	MaxBackoff       time.Duration
	MaxRetryAfter    time.Duration
	OfflineWait      time.Duration
	OfflineWaitSet   bool
	InfiniteOffline  bool
	InfiniteThrottle bool
	Retry            RetryScheduler
	OnPauseState     func(state, lastErr string)
	Now              func() time.Time
	Sleep            func(context.Context, time.Duration) error
	Rand             func() float64
	Keepalive        *Keepalive
	Compress         bool
	mono             func() time.Duration
	fallbackLegacy   sync.Map
	wire             wireLimiter
	wireSent         atomic.Int64
	wireWorkers      int
	wakeOnce         sync.Once
	wake             *wakeNotifier
}

type sendAttempt struct {
	p                 *RoutePacer
	t                 *Transport
	req               SendRequest
	client            *http.Client
	body              []byte
	gzipped           bool
	maxRetries        int
	backoff           time.Duration
	maxBackoff        time.Duration
	maxRetryAfter     time.Duration
	throttle          *throttleTracker
	serverRetries     int
	consecutive401    bool
	hadNonStrikeRetry bool
	offline           offlineState
	slotOverruns      int
}

func (p *RoutePacer) Send(ctx context.Context, req SendRequest) error {
	t := p.t
	client := t.HTTP
	if client == nil {
		client = NewHTTPClient()
		defer client.CloseIdleConnections()
	}
	s := &sendAttempt{
		p:             p,
		t:             t,
		req:           req,
		client:        client,
		body:          req.Body,
		maxRetries:    cmp.Or(max(t.MaxRetries, 0), defaultMaxRetries),
		backoff:       cmp.Or(max(t.InitialBackoff, 0), defaultInitialBackoff),
		maxBackoff:    cmp.Or(max(t.MaxBackoff, 0), defaultMaxBackoff),
		maxRetryAfter: cmp.Or(max(t.MaxRetryAfter, 0), defaultMaxRetryAfter),
		throttle:      newThrottleTrackerFor(t.Rand, t.InfiniteThrottle),
	}
	if t.Compress {
		s.body, s.gzipped = gzipBody(req.Body)
	}
	for {
		done, err := s.attempt(ctx)
		if done || err != nil {
			return err
		}
	}
}

func (s *sendAttempt) gateClear(epoch uint64) bool {
	until, cur := s.p.gate.snapshotAt()
	return cur == epoch && remainingUntil(until, s.t.instant()) <= 0
}

func (s *sendAttempt) attempt(ctx context.Context) (bool, error) {
	t, p, req := s.t, s.p, s.req
	if err := ctx.Err(); err != nil {
		return true, err
	}
	until, gateEpoch := p.gate.snapshotAt()
	if wait := remainingUntil(until, t.instant()); wait > 0 {
		return false, t.Keepalive.sleep(ctx, wait, RetryPhaseUpload, 0, t.sleep)
	}
	if req.BeforeAttempt != nil {
		if err := req.BeforeAttempt(ctx); err != nil {
			return true, err
		}
	}
	var bearer string
	var nameProject bool
	var err error
	started := t.instant()
	t.Keepalive.runInFlight(ctx, RetryPhaseSignIn, func() { bearer, nameProject, err = t.credential(ctx, req) })
	if err != nil {
		if retry, ok := errors.AsType[*credentialRetryError](err); ok {
			return false, s.waitOffline(ctx, started, &TransientError{Err: retry.Err}, 0, RetryPhaseSignIn)
		}
		return true, err
	}
	credAt := t.instant()
	wait, reserved := p.reserve(len(req.Body), len(s.body))
	if reserved.gated || reserved.epoch != gateEpoch {
		p.release(reserved)
		return false, nil
	}
	if wait > 0 {
		if err := t.Keepalive.sleep(ctx, wait, RetryPhaseUpload, 0, t.sleep); err != nil {
			p.release(reserved)
			return true, err
		}
	}
	if !s.gateClear(gateEpoch) || credentialStale(credAt, t.instant()) {
		p.release(reserved)
		return false, nil
	}
	path := t.pathFor(req)
	marker, err := req.review.header(ctx, path, nameProject)
	if err != nil {
		p.release(reserved)
		return true, err
	}
	if credentialStale(credAt, t.instant()) && req.review != nil && req.review.last {
		var named bool
		started = t.instant()
		t.Keepalive.runInFlight(ctx, RetryPhaseSignIn, func() { bearer, named, err = t.credential(ctx, req) })
		if err != nil || named != nameProject {
			p.release(reserved)
			if retry, ok := errors.AsType[*credentialRetryError](err); ok {
				return false, s.waitOffline(ctx, started, &TransientError{Err: retry.Err}, 0, RetryPhaseSignIn)
			}
			return err != nil, err
		}
		credAt = t.instant()
	}
	if req.BeforeAttempt != nil {
		if err := req.BeforeAttempt(ctx); err != nil {
			p.release(reserved)
			return true, err
		}
	}
	if !s.gateClear(gateEpoch) || req.review != nil && (credentialStale(credAt, t.instant()) || path != t.pathFor(req)) {
		p.release(reserved)
		return false, nil
	}
	if s.slotOverruns < maxSlotOverruns && p.overran(reserved, t.instant()) {
		p.release(reserved)
		s.slotOverruns++
		return false, nil
	}
	if req.review == nil {
		path = t.pathFor(req)
	}
	return s.post(ctx, reserved, bearer, nameProject, path, marker)
}

func (s *sendAttempt) post(ctx context.Context, reserved slot, bearer string, nameProject bool, path, marker string) (bool, error) {
	t, p, req := s.t, s.p, s.req
	req.marker = marker
	var res postResult
	var doErr error
	started := t.instant()
	t.Keepalive.runInFlight(ctx, RetryPhaseUpload, func() {
		res, doErr = t.postOnce(ctx, s.client, req, s.body, s.gzipped, path, bearer, nameProject)
	})
	if err := req.review.response(res, doErr); err != nil {
		return true, err
	}
	if doErr != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		s.client.CloseIdleConnections()
		s.hadNonStrikeRetry = true
		return false, s.waitOffline(ctx, started, &TransientError{Err: fmt.Errorf("post %s: %w", path, doErr)}, 0, RetryPhaseUpload)
	}
	status := res.status
	if res.captivePortal() {
		s.client.CloseIdleConnections()
		s.hadNonStrikeRetry = true
		return false, s.waitOffline(ctx, started, &TransientError{Err: fmt.Errorf("post %s: HTTP %d from a captive portal or network sign-in page", path, status)}, status, RetryPhaseUpload)
	}
	s.recovered()
	if status != http.StatusUnauthorized {
		s.consecutive401 = false
	}
	reason := sendas.Reason(res.body)
	switch classifyHTTPResponse(status, reason, path != legacyPath(path), nameProject && t.SignIn != nil, s.consecutive401) {
	case actionInspectSuccess:
		final := inspectSuccess(status, res.body)
		if _, ok := errors.AsType[*PermanentError](final); ok || final == nil {
			return true, final
		}
		return true, &TransientError{Err: final}
	case actionFallbackLegacy:
		t.fallbackLegacy.Store(fallbackKey(req), true)
		p.release(reserved)
	case actionRefreshAuth:
		s.consecutive401 = true
		t.Keepalive.runInFlight(ctx, RetryPhaseSignIn, func() { t.SignIn.Refused(ctx, bearer) })
	case actionRetryThrottle:
		return false, s.waitThrottle(ctx, status, res.retryAfter)
	case actionRetryNetwork:
		final := &TransientError{Err: fmt.Errorf("ingest returned HTTP %d after %d attempts", status, s.serverRetries+1), strike: !s.hadNonStrikeRetry}
		return false, s.retryServer(ctx, final, parseRetryAfter(res.retryAfter, t.now(), s.maxRetryAfter), status)
	default:
		return true, t.responseError(ctx, req, status, res.body, reason, bearer, nameProject)
	}
	return false, nil
}

func (s *sendAttempt) waitThrottle(ctx context.Context, status int, retryAfter string) error {
	t := s.t
	s.hadNonStrikeRetry = true
	wait, ok := s.throttle.next(parseRetryAfter(retryAfter, t.now(), retryAfterCeiling))
	if !ok {
		s.p.gate.bump()
		return &TransientError{Err: fmt.Errorf("ingest returned HTTP %d and asked to wait %s, past the %s wait budget", status, wait.Round(time.Second), throttleWaitBudget)}
	}
	resumeAt := t.instant().add(wait)
	s.p.gate.holdAt(resumeAt)
	if t.Retry != nil {
		if err := t.Retry.DeferRetry(PauseStateThrottled, wait); err != nil {
			return err
		}
	}
	if s.throttle.deferWait(wait) && deferProjectWait(ctx, wait, RetryPhaseUpload, status) {
		return &TransientError{Err: fmt.Errorf("ingest returned HTTP %d; upload deferred", status)}
	}
	t.pauseState(PauseStateThrottled, fmt.Sprintf("ingest returned HTTP %d", status))
	err := t.Keepalive.sleep(ctx, wait, RetryPhaseUpload, status, t.sleep)
	s.p.gate.passedAt(resumeAt)
	if err == nil {
		t.pauseState(PauseStateRunning, "")
	}
	return err
}

func (s *sendAttempt) retryServer(ctx context.Context, final error, wait time.Duration, status int) error {
	if s.serverRetries >= s.maxRetries {
		return final
	}
	s.serverRetries++
	if err := s.t.Keepalive.sleep(ctx, max(s.backoff, wait), RetryPhaseUpload, status, s.t.sleep); err != nil {
		return err
	}
	s.backoff = min(s.backoff*2, s.maxBackoff)
	return nil
}
