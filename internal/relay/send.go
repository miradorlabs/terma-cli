package relay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func (s *sender) send(ctx context.Context, pol Policy, first entry, body []byte, fence func() (outcome, time.Duration, string)) (outcome, time.Duration, string, int64) {
	sig, account, project, enrollment := first.signal, s.route.account, s.route.project, ""
	if s.project != nil {
		account, project, enrollment = s.project.account, first.q.Project, s.project.enrollment
	}
	endpoint, gzipped := strings.TrimRight(pol.Endpoint, "/"), false
	if config.IsTermaOTLP(endpoint) {
		body, gzipped = sendas.GzipBody(body)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/"+string(sig), bytes.NewReader(body))
	if err != nil {
		return refused, 0, "bad_endpoint", 0
	}
	bearer := pol.Key
	if bearer == "" {
		token, err := s.r.opts.SignIn.Token(ctx, account)
		if err != nil {
			return keyless, keylessRetry, signInErrPrefix + err.Error(), 0
		}
		if token == "" {
			return keyless, keylessRetry, "no sign-in that may send these parts now", 0
		}
		bearer = token
		req.Header.Set(ProjectHeader, project)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	if gzipped {
		req.Header.Set("Content-Encoding", "gzip")
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("User-Agent", "terma-relay/"+s.r.opts.Version)
	if fence != nil {
		if out, wait, detail := fence(); out != sent {
			return out, wait, detail, 0
		}
	}
	doCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	resp, err := s.r.opts.HTTP.Do(req.WithContext(doCtx))
	if err != nil {
		return retry, 0, err.Error(), 0
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch code := resp.StatusCode; {
	case code != http.StatusRequestEntityTooLarge && sendas.IsWebPage(resp.Header.Get("Content-Type"), answer):
		return retry, max(minBackoff, retryAfter(resp.Header.Get("Retry-After"))), fmt.Sprintf("HTTP %d: %v", code, sendas.ErrWebPage), 0
	case code/100 == 2:
		return sent, 0, "", partialSuccess(answer)
	case pol.Key == "" && sendas.Reason(answer) == sendas.ReasonSignInRetired:
		s.r.opts.SignIn.Retired(bearer)
		return keyless, keylessRetry, fmt.Sprintf("%sretired (HTTP %d %s)", signInErrPrefix, code, sendas.ReasonSignInRetired), 0
	case code == http.StatusUnauthorized && pol.Key == "":
		s.r.opts.SignIn.Refused(ctx, bearer)
		return retry, minBackoff, "HTTP 401: the sign-in's token was refused", 0
	case code == http.StatusForbidden && pol.Key == "":
		reason := sendas.Reason(answer)
		if reason == "ORG_NOT_ACCESSIBLE" && enrollment != "" {
			s.r.nudgeRefresh(enrollment)
		}
		return retry, refusedBackoff, fmt.Sprintf("HTTP 403 %s: the sign-in may not send to this project", reason), 0
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return retry, refusedBackoff, fmt.Sprintf("HTTP %d: the project's key was refused", code), 0
	case code == http.StatusTooManyRequests:
		return retry, max(minBackoff, retryAfter(resp.Header.Get("Retry-After"))), "HTTP 429", 0
	case code/100 == 3 || code == http.StatusRequestTimeout || code == http.StatusNotFound || code >= 500:
		return retry, retryAfter(resp.Header.Get("Retry-After")), fmt.Sprintf("HTTP %d", code), 0
	default:
		return refused, 0, "refused_" + strconv.Itoa(code), 0
	}
}

func (r *Relay) nudgeRefresh(enrollment string) {
	if r.opts.NudgeRefresh == nil {
		return
	}
	r.mu.Lock()
	busy := r.nudging[enrollment]
	r.nudging[enrollment] = true
	r.mu.Unlock()
	if !busy {
		go func() {
			defer func() { r.mu.Lock(); delete(r.nudging, enrollment); r.mu.Unlock() }()
			r.opts.NudgeRefresh(enrollment)
		}()
	}
}

const signInErrPrefix = "the sign-in: "

func partialSuccess(body []byte) int64 {
	for f := range sendas.WireFields(sendas.WireBytes(body, 1)) {
		if f.Num == 1 && f.Type == protowire.VarintType {
			return max(0, int64(f.Varint))
		}
	}
	return 0
}

func retryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	wait := time.Duration(0)
	if at, err := http.ParseTime(v); err == nil {
		wait = time.Until(at)
	} else if secs, err := strconv.Atoi(v); err == nil {
		wait = time.Duration(max(0, min(secs, int(maxRetryAfter/time.Second)))) * time.Second
	}
	return max(0, min(wait, maxRetryAfter))
}

func nextBackoff(prev, floor time.Duration) time.Duration {
	next := max(minBackoff, prev*2, floor)
	limit := maxBackoff
	if floor >= refusedBackoff {
		limit = maxRefusedBackoff
	}
	return min(next, max(limit, floor))
}

func jitter(d, floor time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	spread := int64(d) * 2 / 5
	return max(floor, d-time.Duration(spread/2)+time.Duration(rand.Int64N(spread+1)))
}

func (r *Relay) recoverOutbox() {
	if r.projects() {
		r.recoverProjectOutbox()
		return
	}
	routes, _ := r.outbox.routes()
	for _, rt := range routes {
		r.recoverRoute(rt)
	}
	r.recoverProjectOutbox()
}
func (r *Relay) recoverProjectOutbox() {
	projects, err := r.outbox.projectRoutes()
	retry := err != nil
	if err != nil {
		r.warnf("outbox .projects: %v", err)
	}
	for _, rt := range projects {
		r.deliverMu.Lock()
		if !r.projectRecovered[rt] {
			entries, lerr := r.outbox.listProject(rt)
			if lerr != nil {
				r.warnf("outbox %s: %v", rt, lerr)
				retry = true
			}
			if entries = slices.DeleteFunc(entries, func(e entry) bool { return e.corrupt }); len(entries) > 0 {
				s := r.projectSender(rt)
				for _, e := range s.recover(entries) {
					r.stats.add("recovered_from_outbox", e.records)
				}
				s.poke()
			}
			r.projectRecovered[rt] = lerr == nil
		}
		r.deliverMu.Unlock()
	}
	r.mu.Lock()
	r.projectDiscoverErr = retry
	r.mu.Unlock()
}

func (r *Relay) recoverRoute(rt route) {
	r.deliverMu.Lock()
	defer r.deliverMu.Unlock()
	entries, err := r.outbox.list(rt)
	if err != nil || len(entries) == 0 {
		return
	}
	s := r.sender(rt)
	n := 0
	for _, e := range s.recover(entries) {
		n += e.records
	}
	r.stats.add("recovered_from_outbox", n)
	s.poke()
}
