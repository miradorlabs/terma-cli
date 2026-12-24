//go:build !windows

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

const (
	chaosAccessTTL      = 75 * time.Second
	chaosPolicyRevision = 7
)

type chaosUser struct{ name, id, org, project string }

var chaosUsers = []*chaosUser{
	{"alice", accountUser, accountOrg, "aaaaaaaa-1111-4111-8111-111111111111"},
	{"bob", anotherUser, "bbbbbbbb-2222-4222-8222-222222222222", "bbbbbbbb-1111-4111-8111-111111111111"},
}

type chaosGrant struct {
	user          *chaosUser
	id            string
	current, last string
	ended         bool
}

type chaosAccess struct {
	grant   *chaosGrant
	expires time.Time
	lost    bool
}

type chaosEdge struct {
	mu      sync.Mutex
	mode    string
	hits    int
	release chan struct{}
}

func (e *chaosEdge) set(mode string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.release != nil {
		close(e.release)
	}
	e.mode, e.hits, e.release = mode, 0, make(chan struct{})
}

func (e *chaosEdge) landed() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hits
}

func (e *chaosEdge) serve(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	e.mu.Lock()
	mode, release := e.mode, e.release
	if mode != "" {
		e.hits++
	}
	if mode == "watch" {
		mode = ""
	}
	e.mu.Unlock()
	drop := func() {
		if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = c.Close()
		}
	}
	switch mode {
	case "down":
		http.Error(w, "down for chaos", http.StatusServiceUnavailable)
	case "throttled":
		w.Header().Set("Retry-After", "1")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	case "reset":
		drop()
	case "ack_lost":
		next(httptest.NewRecorder(), r)
		drop()
	case "slow":
		select {
		case <-release:
		case <-r.Context().Done():
		}
		next(w, r)
	case "truncated":
		rec := httptest.NewRecorder()
		next(rec, r)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", fmt.Sprint(rec.Body.Len()))
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes()[:rec.Body.Len()/2])
	case "hang_unprocessed":
		<-release
		drop()
	case "hang_processed":
		next(httptest.NewRecorder(), r)
		<-release
		drop()
	case "":
		next(w, r)
	default:
		answerBadly(mode, w, r, release, next)
	}
}

type chaosCloud struct {
	sb                *Sandbox
	ingest, auth, api chaosEdge

	mu      sync.Mutex
	minted  int32
	access  map[string]chaosAccess
	refresh map[string]*chaosGrant
	codes   map[string]*chaosUser
	reused  int

	syncedAt, membersAt time.Time
	lostHits            int
	rotationDown        bool
	policyUnset         bool
	policyRevision      int
	policyHits          int
}

func newChaosCloud(sb *Sandbox) *chaosCloud {
	c := &chaosCloud{sb: sb, access: map[string]chaosAccess{}, refresh: map[string]*chaosGrant{}, codes: map[string]*chaosUser{}, policyRevision: chaosPolicyRevision}
	c.ingest.set("")
	c.auth.set("")
	c.api.set("")
	return c
}

func (c *chaosCloud) mintLocked(prefix string) string {
	c.minted++
	return secretLike(prefix, c.minted)
}

func (c *chaosCloud) delegate(u *chaosUser) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	code := c.mintLocked(userCodePrefix)
	c.codes[code] = u
	return code
}

func (c *chaosCloud) revokeAccessTokens() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for token, a := range c.access {
		a.expires = time.Time{}
		c.access[token] = a
	}
}

func (c *chaosCloud) reusedTokens() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reused
}

func (c *chaosCloud) owner(authorization string) *chaosUser {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, ok := c.access[strings.TrimPrefix(authorization, "Bearer ")]; ok {
		return a.grant.user
	}
	return nil
}

func (c *chaosCloud) front(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case isIngest(r):
		c.ingest.serve(w, r, c.serveIngest)
	case r.URL.Path == "/v1/auth/user/token", r.URL.Path == "/v1/auth/user/token/recover":
		c.auth.serve(w, r, c.serveToken)
	case strings.HasPrefix(r.URL.Path, "/v1/auth/user/revoke"):
		c.api.serve(w, r, c.serveRevoke)
	default:
		if r.URL.Path == "/v1/policy" {
			c.mu.Lock()
			c.policyHits++
			c.mu.Unlock()
		}
		c.api.serve(w, r, c.serveAPI)
	}
	return true
}

func (c *chaosCloud) authorize(w http.ResponseWriter, r *http.Request) *chaosUser {
	c.mu.Lock()
	a, ok := c.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	now := time.Now()
	syncing, gone := now.Before(c.syncedAt), ok && a.lost
	if gone && (!syncing || isDataHost(r)) {
		c.lostHits++
	}
	live := ok && !a.grant.ended && now.Before(a.expires) && !gone
	waiting := live && now.Before(c.membersAt)
	c.mu.Unlock()
	switch {
	case waiting, gone && syncing && !isDataHost(r):
		refuse(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "AUTHORIZATION_UNAVAILABLE", chaosUnavailable)
		return nil
	case !live:
		refuse(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "", "invalid or expired user token")
		return nil
	}
	return a.grant.user
}

func (c *chaosCloud) serveIngest(w http.ResponseWriter, r *http.Request) {
	if c.authorize(w, r) == nil {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, chaosIngestLimit+1))
	if err != nil || len(body) > chaosIngestLimit {
		refuse(w, r, http.StatusBadRequest, "INVALID_ARGUMENT", "", "failed to read request body")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	c.sb.Receiver.srv.Handler.ServeHTTP(w, r)
}

func (c *chaosCloud) serveToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GrantType    string `json:"grant_type"`
		Code         string `json:"code"`
		RefreshToken string `json:"refresh_token"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	c.mu.Lock()
	defer c.mu.Unlock()
	var g *chaosGrant
	switch {
	case body.Code != "":
		u := c.codes[body.Code]
		delete(c.codes, body.Code)
		if u != nil {
			g = &chaosGrant{user: u, id: fmt.Sprintf("chaos-%d", c.minted), current: c.mintLocked(userRefreshPrefix)}
			c.refresh[g.current] = g
		}
	case c.refresh[body.RefreshToken] != nil:
		g = c.refresh[body.RefreshToken]
		if body.RefreshToken == g.current || body.RefreshToken == g.last {
			c.killAccessLocked(g)
		}
		if c.rotationDown {
			refuse(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "", "backend temporarily unavailable")
			return
		}
		switch body.RefreshToken {
		case g.current:
			g.last, g.current = g.current, c.mintLocked(userRefreshPrefix)
			c.refresh[g.current] = g
		case g.last:
		default:
			c.reused++
			g.ended = true
		}
	}
	if g == nil || g.ended {
		reason := ""
		if strings.HasSuffix(r.URL.Path, "/recover") {
			reason = "SESSION_ENDED"
		}
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHENTICATED", reason, "invalid or expired credentials")
		return
	}
	access := c.mintLocked(userAccessPrefix)
	c.access[access] = chaosAccess{grant: g, expires: time.Now().Add(chaosAccessTTL)}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "refresh_token": g.current, "token_type": "Bearer",
		"expires_in": int(chaosAccessTTL / time.Second), "session_id": g.id, "family_id": g.id,
		"user": map[string]string{"id": g.user.id, "email": g.user.name + "@terma.test"}})
}

func (c *chaosCloud) serveRevoke(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c.mu.Lock()
	if g := c.refresh[body.RefreshToken]; g != nil {
		g.ended = true
	}
	c.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]string{"enforcement": "ENFORCED"})
}

func (c *chaosCloud) serveAPI(w http.ResponseWriter, r *http.Request) {
	u := c.authorize(w, r)
	if u == nil {
		return
	}
	var out any
	switch r.URL.Path {
	case "/v1/whoami":
		out = map[string]any{"organization_id": "", "auth_type": "user_token", "user_id": u.id, "email": u.name + "@terma.test"}
	case "/v1/organizations":
		out = map[string]any{"organizations": []map[string]any{{"id": u.org, "name": u.name, "role": "admin", "type": "personal"}}}
	case "/v1/projects":
		out = map[string]any{"projects": []map[string]any{{"id": u.project, "name": u.name, "organization_id": u.org, "is_default": true}}}
	case "/v1/policy":
		c.servePolicy(w)
		return
	case "/v1/harness-notifications/poll":
		out = map[string]any{"notifications": []string{}, "next_since": map[string]any{}}
	default:
		writeAuthError(w, http.StatusNotFound, "NOT_FOUND", "", "no coach guide is served here")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
