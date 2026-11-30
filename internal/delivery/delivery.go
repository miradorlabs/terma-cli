package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const LossNoDestination = "no_destination"

type Router struct {
	ConfigDir      string
	StateDir       string
	Version        string
	OTLPPinned     bool
	Consent        func(tool string, c hookrun.Consent) bool
	EnrolledUser   func(profile string, team routing.Team, endpoint, account string) string
	SignIn         SignIn
	loadState      func(stateDir, profile string) (routing.State, bool, error)
	now            func() time.Time
	maxConcurrency int
}

type SignIn = sendas.SignIn

type Result struct {
	Sent, Held, Failed, Expired, Pruned, Dropped, Unroutable, Withheld int
	Routed                                                             bool
	Blocked, Unrouted                                                  int
	Discarded                                                          int
	Skipped                                                            bool
	Reason                                                             spool.SkipReason
	NextAttempt                                                        time.Time
	Err                                                                error
	Failures                                                           []Failure
	Waiting                                                            []Wait
	Endpoints                                                          []string
}

type Failure struct {
	ProjectID, Endpoint string
	Err                 error
	RetryAt             time.Time
}

type Wait struct {
	ProjectID string
	RetryAt   time.Time
}

func (r Result) Lost() bool {
	return r.Expired > 0 || r.Pruned > 0 || r.Dropped > 0 || r.Unroutable > 0
}

func (r Router) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r Router) Flush(ctx context.Context, s *spool.Spool, cfg *config.Config, force bool, minInterval time.Duration) Result {
	var res Result
	res.Routed = true
	now := r.currentTime()
	serverKey := cfg.ServerKeySignIn
	account := ""
	if !serverKey && r.SignIn != nil {
		account = r.SignIn.Account()
	}
	httpClient := newHTTPClient()
	defer httpClient.CloseIdleConnections()
	p := &pass{
		r: r, s: s, cfg: cfg, force: force, now: now, res: &res, http: httpClient,
		serverKey: serverKey, account: account,
		failed: map[string]bool{}, waiting: map[string]bool{}, accepted: map[string]bool{},
		routes: routeCache{}, profiles: map[string]*config.Config{},
	}
	fr := s.Flush(ctx, spool.SenderFunc(p.routed), spool.FlushOptions{Force: force, MinInterval: minInterval, Now: now})
	res.Endpoints = slices.Sorted(maps.Keys(p.accepted))
	res.Held = fr.Held
	res.Failed = fr.Failed
	res.Expired = fr.Expired
	res.Pruned = fr.Pruned
	res.Dropped = fr.Dropped
	res.Skipped = fr.Skipped
	res.Reason = fr.Reason
	res.NextAttempt = s.NextAttempt()
	res.Err = fr.Err
	return res
}

type pass struct {
	r                         Router
	s                         *spool.Spool
	cfg                       *config.Config
	force                     bool
	now                       time.Time
	res                       *Result
	http                      *http.Client
	serverKey                 bool
	account                   string
	failed, waiting, accepted map[string]bool
	routes                    routeCache
	profiles                  map[string]*config.Config
	prunedNoDest              bool
}

func (p *pass) skipSend(dest, id string) bool {
	if p.failed[dest] {
		return true
	}
	if next := p.s.RetryAt(dest); !p.force && p.now.Before(next) {
		if !p.waiting[dest] {
			p.waiting[dest] = true
			p.res.Waiting = append(p.res.Waiting, Wait{ProjectID: id, RetryAt: next})
		}
		return true
	}
	return false
}

func (p *pass) recordOutcome(ctx context.Context, dest, id, key, endpoint string, count int, err error) error {
	if err != nil {
		p.r.refused(ctx, p.serverKey, key, err)
		p.failed[dest] = true
		f := Failure{ProjectID: id, Endpoint: endpoint, Err: err}
		if ctx.Err() == nil || !isContextErr(err) {
			f.RetryAt = p.s.DestinationFailed(dest, p.r.currentTime())
		}
		p.res.Failures = append(p.res.Failures, f)
		return fmt.Errorf("%s (%s): %w", id, endpoint, err)
	}
	p.s.DestinationDelivered(dest, p.r.currentTime())
	p.accepted[endpoint] = true
	p.res.Sent += count
	return nil
}

func (p *pass) settle(held, undelivered []spool.Event, errs []error) ([]spool.Event, error) {
	if len(undelivered) > 0 {
		return held, &spool.PartialDelivery{Undelivered: undelivered, Err: errors.Join(errs...)}
	}
	return held, nil
}

func (r Router) credential(ctx context.Context, serverKey bool, account, projectID string) (string, error) {
	if serverKey {
		return keystore.Get(r.ConfigDir, projectID)
	}
	if r.SignIn == nil || account == "" {
		return "", nil
	}
	return r.SignIn.Token(ctx, account)
}

func (r Router) refused(ctx context.Context, serverKey bool, token string, err error) {
	ingest, ok := errors.AsType[*IngestError](err)
	if serverKey || r.SignIn == nil || !ok {
		return
	}
	switch {
	case ingest.Retired():
		r.SignIn.Retired(token)
	case ingest.Status == http.StatusUnauthorized:
		r.SignIn.Refused(ctx, token)
	}
}

func (r Router) Allowed(org config.Policy, projectID string, e spool.Event) bool {
	org = routing.EffectivePolicy(r.StateDir, org, projectID)
	return org.Admits(e.Repository) && r.mayLeave(org, e)
}

func (r Router) mayLeave(pol config.Policy, e spool.Event) bool {
	if pol.CollectsNothing || e.Global && !pol.Global() {
		return false
	}
	prompts, toolContent := pol.Content()
	switch e.Name {
	case semconv.TermaAssistantMessageEvent, semconv.TermaSessionTitleEvent:
		return prompts && r.consented(e, pol.Global())
	case semconv.TermaToolResultEvent:
		return toolContent && r.consented(e, pol.Global())
	}
	return true
}

func (r Router) consented(e spool.Event, global bool) bool {
	tool, _ := e.Attrs[semconv.GenAIMainAgentNameKey].(string)
	return r.Consent != nil && r.Consent(tool, hookrun.ConsentFor(r.ConfigDir, global))
}

func (r Router) Endpoint(cfg *config.Config, projectID string) string {
	if r.OTLPPinned || !cfg.ServerKeySignIn {
		return cfg.OTLPURL
	}
	if h, ok := keystore.HostsFor(r.ConfigDir, projectID); ok && h.OTLP != "" {
		return h.OTLP
	}
	return cfg.OTLPURL
}
