package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

var (
	userTokenPrefix    = "ter" + "_usr_"
	refreshTokenPrefix = "mir" + "_urf_"
	legacyTokenPrefix  = "ter" + "_cli_"
)

func fakeUserToken(user string) string { return userTokenPrefix + cmp.Or(user, "u-1") }

type fakeAuth struct {
	srv                 *httptest.Server
	revokes             atomic.Int32
	whoamis             atomic.Int32
	deadToken           string
	policyBody          string
	policies            atomic.Int32
	orgLists            atomic.Int32
	orgs                []organization
	userOrgs            map[string][]organization
	orgsDown            bool
	projectsUnavailable bool
	orgGone             string
	orgGonePolicyOnly   string
	projects            map[string][]project
	goneProjects        map[string]bool
	forbiddenProjects   map[string]bool
	slow                func(*http.Request)
	serverKeys          map[string]string
	keyPolicies         atomic.Int32
	keyPermissions      map[string]map[string]bool
	grants              map[string]fakeGrant
	exchanges           atomic.Int32
	scopedPolicies      bool
	policyBodies        map[string]string
	mu                  sync.Mutex
	verifiers           []string
	installations       []string
	revoked             []string
	legacyRevoked       []string
	revoking            chan struct{}
	holdRevokes         chan struct{}
	onPolicy            func(w http.ResponseWriter, r *http.Request) bool
	coachGuide          *api.CoachGuide
}

type fakeGrant struct {
	user      string
	delegated bool
}

var fakeOrgs = []organization{
	{ID: "11111111-1111-4111-8111-111111111111", Name: "Acme", Role: "admin", Type: "personal"},
}

func orgA() organization { return fakeOrgs[0] }
func asPersonal(o organization) organization {
	o.Type = "personal"
	return o
}

func orgB() organization {
	return organization{ID: "22222222-2222-4222-8222-222222222222", Name: "Beta Labs", Role: "member", Type: "shared"}
}

func newFakeAuth(t *testing.T) *fakeAuth {
	t.Helper()
	f := &fakeAuth{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAuth) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if _, ok := f.serverKeys[token]; ok {
		f.serveServerKey(w, r, token)
		return
	}
	switch r.URL.Path {
	case "/v1/auth/user/token":
		f.serveToken(w, r)
		return
	case "/v1/auth/user/revoke":
		var body struct {
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if f.revoking != nil {
			f.revoking <- struct{}{}
			<-f.holdRevokes
		}
		f.revokes.Add(1)
		f.mu.Lock()
		f.revoked = append(f.revoked, body.RefreshToken)
		f.mu.Unlock()
		fmt.Fprint(w, `{"enforcement":"ENFORCED"}`)
		return
	case "/v1/auth/cli/revoke":
		f.mu.Lock()
		f.legacyRevoked = append(f.legacyRevoked, token)
		f.mu.Unlock()
		fmt.Fprint(w, `{}`)
		return
	}
	user, ok := strings.CutPrefix(token, userTokenPrefix)
	if !ok || user == "" || token == f.deadToken {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"code":"UNAUTHENTICATED","message":"invalid token"}}`)
		return
	}
	orgs := f.orgs
	if orgs == nil {
		orgs = fakeOrgs
	}
	if own, ok := f.userOrgs[user]; ok {
		orgs = own
	}
	member := func(org string) bool {
		return slices.ContainsFunc(orgs, func(o organization) bool { return o.ID == org })
	}
	projectsOf := func(org string) []project {
		if f.projects != nil {
			return f.projects[org]
		}
		return projectsIn(org)
	}
	switch r.URL.Path {
	case "/v1/coach/guide":
		if f.coachGuide == nil {
			unavailable(w)
			return
		}
		_ = json.NewEncoder(w).Encode(f.coachGuide)
	case "/v1/whoami":
		f.whoamis.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"organization_id": "", "auth_type": "user_token", "user_id": user, "email": "dev@example.com",
		})
	case "/v1/organizations":
		f.orgLists.Add(1)
		if f.orgsDown {
			unavailable(w)
			return
		}
		_ = json.NewEncoder(w).Encode(listOrganizationsResponse{Organizations: orgs})
	case "/v1/projects":
		if f.slow != nil {
			f.slow(r)
		}
		org := r.URL.Query().Get("organization_id")
		switch {
		case org == "":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"code":"INVALID_ARGUMENT","message":"organization_id is required"}}`)
		case org == f.orgGone:
			orgNotAccessible(w)
		case f.projectsUnavailable || !member(org):
			unavailable(w)
		default:
			_ = json.NewEncoder(w).Encode(listProjectsResponse{Projects: projectsOf(org)})
		}
	case "/v1/policy":
		if f.slow != nil {
			f.slow(r)
		}
		f.policies.Add(1)
		if f.onPolicy != nil && f.onPolicy(w, r) {
			return
		}
		projectID := r.URL.Query().Get("project_id")
		if projectID == "" {
			http.Error(w, "missing project_id", http.StatusBadRequest)
			return
		}
		if f.goneProjects[projectID] {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":"PERMISSION_DENIED","reason":"PROJECT_NOT_FOUND","message":"project not found"}}`)
			return
		}
		if f.forbiddenProjects[projectID] {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":"PERMISSION_DENIED","message":"forbidden"}}`)
			return
		}
		if f.orgGone != "" && slices.ContainsFunc(projectsOf(f.orgGone), func(p project) bool { return p.ID == projectID }) {
			orgNotAccessible(w)
			return
		}
		if f.orgGonePolicyOnly != "" && slices.ContainsFunc(projectsOf(f.orgGonePolicyOnly), func(p project) bool { return p.ID == projectID }) {
			orgNotAccessible(w)
			return
		}
		if f.scopedPolicies && !slices.ContainsFunc(orgs, func(o organization) bool {
			return slices.ContainsFunc(projectsOf(o.ID), func(p project) bool { return p.ID == projectID })
		}) {
			unavailable(w)
			return
		}
		if body, ok := f.policyBodies[projectID]; ok {
			fmt.Fprint(w, body)
		} else if f.policyBody != "" {
			fmt.Fprint(w, f.policyBody)
		} else {
			fmt.Fprint(w, `{"policy":null}`)
		}
	default:
		http.NotFound(w, r)
	}
}

func unavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprint(w, `{"error":{"code":"UNAVAILABLE","reason":"AUTHORIZATION_UNAVAILABLE","message":"authorization is temporarily unavailable"}}`)
}

func orgNotAccessible(w http.ResponseWriter) {
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprint(w, `{"error":{"code":"PERMISSION_DENIED","reason":"ORG_NOT_ACCESSIBLE","message":"organization not accessible"}}`)
}

func (f *fakeAuth) serveToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GrantType      string `json:"grant_type"`
		Code           string `json:"code"`
		CodeVerifier   string `json:"code_verifier"`
		RedirectPort   *int   `json:"redirect_port"`
		InstallationID string `json:"installation_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	refuse := func() {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"code":"UNAUTHENTICATED","message":"invalid or expired credentials"}}`)
	}
	if body.GrantType != "authorization_code" {
		refuse()
		return
	}
	f.mu.Lock()
	grant, ok := f.grants[body.Code]
	delete(f.grants, body.Code)
	f.verifiers = append(f.verifiers, body.CodeVerifier)
	f.installations = append(f.installations, body.InstallationID)
	f.mu.Unlock()
	if !ok || body.RedirectPort == nil || (*body.RedirectPort == 0) != grant.delegated || body.CodeVerifier == "" || body.InstallationID == "" {
		refuse()
		return
	}
	n := f.exchanges.Add(1)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": fakeUserToken(grant.user), "refresh_token": fmt.Sprintf("%sgranted_%d", refreshTokenPrefix, n),
		"token_type": "Bearer", "expires_in": 3600, "session_id": fmt.Sprintf("s-granted-%d", n),
		"family_id": fmt.Sprintf("s-granted-%d", n),
		"user":      map[string]string{"id": grant.user, "email": "dev@example.com"},
	})
}

func (f *fakeAuth) grant(code, user string) { f.addGrant(code, fakeGrant{user: user, delegated: true}) }

func (f *fakeAuth) grantLoopback(code, user string) { f.addGrant(code, fakeGrant{user: user}) }

func (f *fakeAuth) addGrant(code string, g fakeGrant) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.grants == nil {
		f.grants = map[string]fakeGrant{}
	}
	f.grants[code] = g
}

func (f *fakeAuth) verifiersSent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.verifiers...)
}

func (f *fakeAuth) installationsSent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.installations...)
}

func (f *fakeAuth) revokedTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.revoked...)
}

func (f *fakeAuth) legacyRevokedTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.legacyRevoked...)
}

func projectsIn(org string) []project {
	switch org {
	case orgA().ID:
		return []project{
			{ID: "aaaaaaaa-0000-4000-8000-000000000001", Name: "Acme Web", OrganizationID: org, IsDefault: true},
		}
	case orgB().ID:
		return []project{{ID: "bbbbbbbb-0000-4000-8000-000000000001", Name: "Beta Core", OrganizationID: org, IsDefault: true}}
	}
	return nil
}

func authSandbox(t *testing.T, f *fakeAuth) {
	t.Helper()
	useConfigDir(t, t.TempDir())
	t.Setenv("TERMA_API_URL", f.srv.URL)
	t.Setenv("TERMA_AUTH_URL", f.srv.URL)
	t.Setenv("TERMA_APP_URL", f.srv.URL)
	t.Setenv("TERMA_OTLP_URL", f.srv.URL)
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_ENV", "")
	t.Setenv("TERMA_PROFILE", "")
	t.Chdir(t.TempDir())
}

func storedSession(f *fakeAuth) *auth.Credential {
	return storedSessionOf(f, "u-1")
}

func storedSessionOf(f *fakeAuth, user string) *auth.Credential {
	return &auth.Credential{
		AccessToken:  fakeUserToken(user),
		RefreshToken: refreshTokenPrefix + "stored-" + user,
		ExpiresAt:    time.Now().Add(time.Hour),
		SessionID:    "s-stored-" + user,
		FamilyID:     "s-stored-" + user,
		AuthURL:      f.srv.URL,
		UserID:       user,
		UserEmail:    "dev@example.com",
	}
}

func saveSignIn(dir string, cred *auth.Credential) error {
	if _, err := auth.SaveCredential(dir, config.DefaultProfile, cred); err != nil {
		return err
	}
	return config.UpdateProfile(dir, config.DefaultProfile, func(p *config.Profile) { p.Account = cred.Account() })
}
