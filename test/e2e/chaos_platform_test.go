//go:build !windows

package e2e

import (
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

const (
	chaosIngestLimit   = 4 << 20
	chaosUnavailable   = "authorization is temporarily unavailable, or this team or organization isn't known to be yours yet; retry, and check the id"
	chaosStall         = 16 * time.Second
	chaosStatusExpired = 16
	chaosStatusDown    = 14
	chaosStatusInvalid = 3
)

func isIngest(r *http.Request) bool {
	return r.URL.Path == "/v1/logs" || r.URL.Path == "/v1/traces" || r.URL.Path == "/v1/metrics"
}

func isDataHost(r *http.Request) bool {
	return r.URL.Path == "/v1/identity" || r.URL.Path == "/v1/coach/guide" || r.URL.Path == "/v1/harness-notifications/poll"
}

func refuse(w http.ResponseWriter, r *http.Request, status int, code, reason, message string) {
	if status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "5")
	}
	if !isIngest(r) {
		writeAuthError(w, status, code, reason, message)
		return
	}
	number := map[int]int{http.StatusUnauthorized: chaosStatusExpired, http.StatusServiceUnavailable: chaosStatusDown, http.StatusBadRequest: chaosStatusInvalid}[status]
	if strings.Contains(r.Header.Get("Content-Type"), "protobuf") {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(status)
		_, _ = w.Write(wireStatus(number, reason, message))
		return
	}
	body := map[string]any{"code": number, "message": message}
	if reason != "" {
		body["details"] = []map[string]string{{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": reason, "domain": "gateway"}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func wireStatus(code int, reason, message string) []byte {
	field := func(b []byte, n protowire.Number, v string) []byte {
		return protowire.AppendString(protowire.AppendTag(b, n, protowire.BytesType), v)
	}
	out := field(protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), uint64(code)), 2, message)
	if reason != "" {
		info := field(field(nil, 1, reason), 2, "gateway")
		out = field(out, 3, string(field(field(nil, 1, "type.googleapis.com/google.rpc.ErrorInfo"), 2, string(info))))
	}
	return out
}

func answerBadly(mode string, w http.ResponseWriter, r *http.Request, release <-chan struct{}, next http.HandlerFunc) {
	page := func(status int, body string) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "<!DOCTYPE html><html><body>"+body+"</body></html>")
	}
	if code, ok := strings.CutPrefix(mode, "refusal_page_"); ok {
		status, _ := strconv.Atoi(code)
		page(status, "Blocked by network policy")
		return
	}
	switch mode {
	case "bad_gateway":
		page(http.StatusBadGateway, "Bad gateway")
	case "block_page":
		page(http.StatusOK, "Sign in to use this network")
	case "login_redirect":
		w.Header().Set("Location", "https://login.network.test/")
		page(http.StatusFound, "Sign in to use this network")
	case "empty_ok":
		w.WriteHeader(http.StatusOK)
	case "internal_error":
		writeAuthError(w, http.StatusInternalServerError, "INTERNAL", "", "internal error")
	case "unavailable":
		refuse(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "AUTHORIZATION_UNAVAILABLE", chaosUnavailable)
	case "stored_unavailable":
		next(httptest.NewRecorder(), r)
		refuse(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "", "failed to publish ai events")
	case "stall":
		next(httptest.NewRecorder(), r)
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(chaosStall):
		}
		refuse(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "", "failed to publish ai events")
	case "superseded":
		writeAuthError(w, http.StatusConflict, "ABORTED", "REFRESH_SUPERSEDED", "a newer rotation of this session was published first")
	default:
		panic("no chaos mode " + mode)
	}
}

func (c *chaosCloud) flushCache(lost, restored time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for token, a := range c.access {
		a.lost = true
		c.access[token] = a
	}
	c.syncedAt, c.membersAt, c.lostHits = lost, restored, 0
}

func (c *chaosCloud) lostTokensRefused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lostHits
}

func (c *chaosCloud) killAccessLocked(g *chaosGrant) {
	for token, a := range c.access {
		if a.grant == g {
			a.expires = time.Time{}
			c.access[token] = a
		}
	}
}

func (c *chaosCloud) servePolicy(w http.ResponseWriter) {
	c.mu.Lock()
	unset, revision := c.policyUnset, c.policyRevision
	c.mu.Unlock()
	out := map[string]any{"is_default": true}
	if !unset {
		out = map[string]any{"is_default": false, "revision": revision, "updated_at": "2026-09-30T12:27:05Z", "policy": map[string]any{"version": "1.1", "terma": map[string]any{
			"git_hooks": true, "capture": map[string]bool{"exclude_prompts": false, "exclude_tool_content": false},
			"per_repository": map[string][]string{"repositories": c.sb.Repositories},
		}}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (c *chaosCloud) setPolicy(unset bool, revision int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.policyUnset, c.policyRevision = unset, revision
}

func (c *chaosCloud) policyAsked() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.policyHits
}

func flushPlatformCache(c *chaosRun, rng *rand.Rand) bool {
	synced := time.Now().Add(between(rng, 500*time.Millisecond, 2*time.Second))
	restored := synced.Add(between(rng, 500*time.Millisecond, 2*time.Second))
	c.cloud.flushCache(synced, restored)
	time.Sleep(time.Until(restored))
	return waitFor(5*time.Second, func() bool { return c.cloud.lostTokensRefused() > 0 })
}

func failRefreshAfterRevoke(c *chaosRun, rng *rand.Rand) bool {
	c.cloud.mu.Lock()
	c.cloud.rotationDown = true
	c.cloud.mu.Unlock()
	c.expireAccessToken()
	defer func() {
		c.cloud.mu.Lock()
		c.cloud.rotationDown = false
		c.cloud.mu.Unlock()
	}()
	c.cloud.auth.set("watch")
	defer c.cloud.auth.set("")
	return c.holdUntilHit(&c.cloud.auth, between(rng, time.Second, 4*time.Second))
}

var chaosAPIModes = []string{"unavailable", "internal_error", "bad_gateway", "block_page", "login_redirect", "empty_ok", "down", "reset"}

func degradePolicy(c *chaosRun, rng *rand.Rand) bool {
	mode := append([]string{"unset", "older"}, chaosAPIModes...)[rng.Intn(len(chaosAPIModes)+2)]
	switch mode {
	case "unset":
		c.cloud.setPolicy(true, 0)
		mode = "watch"
	case "older":
		c.cloud.setPolicy(false, chaosPolicyRevision-1)
		mode = "watch"
	}
	before := c.cloud.policyAsked()
	c.cloud.api.set(mode)
	defer func() {
		c.cloud.api.set("")
		c.cloud.setPolicy(false, chaosPolicyRevision)
	}()
	if !c.agePolicy() {
		return false
	}
	if pid := c.sb.relayPID(); pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	landed := waitFor(12*time.Second, func() bool { return c.cloud.policyAsked() > before })
	time.Sleep(between(rng, 500*time.Millisecond, 2*time.Second))
	return landed
}

func (c *chaosRun) agePolicy() bool {
	path := filepath.Join(c.sb.TermaConfig, "routing", "default.json")
	unlock, ok := chaosLock(path+".lock", 2*time.Second)
	if !ok {
		return false
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var state map[string]any
	if json.Unmarshal(data, &state) != nil {
		return false
	}
	projects, _ := state["projects"].([]any)
	for _, p := range projects {
		if project, ok := p.(map[string]any); ok {
			if policy, ok := project["policy"].(map[string]any); ok {
				policy["fetched_at"] = time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
			}
		}
	}
	data, _ = json.Marshal(state)
	next := path + ".chaos"
	return len(projects) > 0 && os.WriteFile(next, data, 0o600) == nil && os.Rename(next, path) == nil
}

func setUpDuringOutage(c *chaosRun, rng *rand.Rand) bool {
	c.world.Lock()
	defer c.world.Unlock()
	mode := chaosAPIModes[rng.Intn(len(chaosAPIModes))]
	c.cloud.api.set(mode)
	_ = c.trySignIn(c.user)
	landed := c.cloud.api.landed() > 0
	c.cloud.api.set("")
	c.signIn(c.user)
	return landed
}

func burstHooks(c *chaosRun, _ *rand.Rand) bool {
	c.world.RLock()
	defer c.world.RUnlock()
	done := make(chan struct{})
	for _, w := range c.crowd {
		id := c.user.name + "-burst-" + w.label() + "-" + time.Now().Format("150405.000")
		go func() {
			w.session(strings.ReplaceAll(id, ".", "-"), false)
			done <- struct{}{}
		}()
	}
	for range c.crowd {
		<-done
	}
	return true
}
