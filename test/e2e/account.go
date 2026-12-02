package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

type Account struct {
	srv                            *httptest.Server
	token                          string
	withholdPrompts, withholdTools atomic.Bool
	mu                             sync.Mutex
	desktopRefresh                 string
	delegated                      map[string]delegatedCode
	delegations                    atomic.Int32
	issued                         map[string]bool
	revoked                        []string
	refuseDelegation               string
}

type delegatedCode struct {
	challenge, label string
	n                int32
}

const (
	accountOrg      = "11111111-1111-4111-8111-111111111111"
	accountUser     = "22222222-2222-4222-8222-222222222222"
	otherOrg        = "33333333-3333-4333-8333-333333333333"
	otherOrgProject = "proj_other_org"
	desktopSession  = "33333333-3333-4333-8333-333333333333"
)

var (
	userAccessPrefix  = "ter" + "_usr_"
	userRefreshPrefix = "mir" + "_urf_"
	userCodePrefix    = "mir" + "_ucd_"
)

func secretLike(prefix string, n int32) string { return fmt.Sprintf("%s%032x", prefix, n) }

var accountToken = secretLike(userAccessPrefix, 1)

const accountInstallation = "44444444-4444-4444-8444-444444444444"

func personBearer() string { return "Bearer " + accountToken }

func (a *Account) accountKey() string {
	sum := sha256.Sum256([]byte(a.srv.URL + "\n" + accountUser))
	return hex.EncodeToString(sum[:])[:16]
}

func (sb *Sandbox) StartAccount() *Account {
	if sb.account != nil {
		return sb.account
	}
	a := &Account{token: accountToken, desktopRefresh: secretLike(userRefreshPrefix, 0xde5c0),
		delegated: map[string]delegatedCode{}, issued: map[string]bool{}}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/user/delegate":
			a.serveDelegate(w, r)
			return
		case "/v1/auth/user/token":
			if a.serveDelegatedExchange(w, r) {
				return
			}
		case "/v1/auth/user/revoke":
			a.serveRevoke(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+a.token {
			writeAuthError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "invalid token")
			return
		}
		switch r.URL.Path {
		case "/v1/whoami":
			_ = json.NewEncoder(w).Encode(map[string]any{"organization_id": "", "auth_type": "user_token", "user_id": accountUser, "email": "live@terma.test"})
		case "/v1/organizations":
			orgs := []map[string]any{
				{"id": accountOrg, "name": "Live", "role": "admin", "type": "personal"},
				{"id": otherOrg, "name": "Elsewhere", "role": "member", "type": "shared"},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"organizations": orgs})
		case "/v1/projects":
			if r.URL.Query().Get("organization_id") != accountOrg {
				writeAuthError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "", "organization_id is required with a user token")
				return
			}
			projects := []map[string]any{
				{"id": sb.ProjectID, "name": "Live", "organization_id": accountOrg},
				{"id": "proj_other", "name": "Other", "organization_id": accountOrg},
			}
			if len(sb.OtherOrganization) > 0 {
				projects = append(projects, map[string]any{"id": otherOrgProject, "name": "Elsewhere", "organization_id": accountOrg})
			}
			if !sb.noDefault {
				projects = append(projects, map[string]any{"id": sb.DefaultProject, "name": "Default", "organization_id": accountOrg, "is_default": true})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": projects})
		case "/v1/policy":
			if r.URL.Query().Get("project_id") == "" {
				http.Error(w, "missing policy project_id", http.StatusBadRequest)
				return
			}
			project := r.URL.Query().Get("project_id")
			list := sb.Repositories
			if project == otherOrgProject {
				list = sb.OtherOrganization
			}
			repos, _ := json.Marshal(append([]string{}, list...))
			coverage := fmt.Sprintf(`"per_repository":{"repositories":%s}`, repos)
			isDefault := project == sb.DefaultProject && !sb.noDefault
			switch {
			case isDefault && sb.GlobalDefault:
				coverage = `"global":{}`
			case isDefault:
				coverage = `"per_repository":{"repositories":[]}`
			}
			fmt.Fprintf(w, `{"is_default":%t,"policy":{"version":"1.1","terma":{%s,"git_hooks":true,"capture":{"exclude_prompts":%t,"exclude_tool_content":%t}}},"revision":1,"updated_at":"2026-09-30T12:27:05Z"}`, isDefault, coverage, a.withholdPrompts.Load(), a.withholdTools.Load())
		default:
			http.NotFound(w, r)
		}
	}))
	sb.T.Cleanup(a.srv.Close)
	sb.ExtraEnv = append(sb.ExtraEnv, "TERMA_AUTH_URL="+a.srv.URL, "TERMA_API_URL="+a.srv.URL, "TERMA_APP_URL="+a.srv.URL)
	sb.account = a
	sb.SignIn("default")
	return a
}

func (sb *Sandbox) SignIn(profile string) {
	a := sb.account
	if installation := filepath.Join(sb.TermaConfig, "installation-id"); !fileExists(installation) {
		sb.writeAbs(installation, accountInstallation+"\n")
	}
	credsPath := filepath.Join(sb.TermaConfig, "user-credentials.json")
	creds := map[string]any{}
	if data, err := os.ReadFile(credsPath); err == nil {
		_ = json.Unmarshal(data, &creds)
	}
	creds[profile] = map[string]any{
		"access_token": a.token, "refresh_token": secretLike(userRefreshPrefix, 1), "expires_at": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		"session_id": "seeded-" + profile, "family_id": "seeded-" + profile,
		"auth_url": a.srv.URL, "user_email": "live@terma.test", "user_id": accountUser,
	}
	data, _ := json.MarshalIndent(creds, "", "  ")
	sb.writeAbs(credsPath, string(data)+"\n")
	path := filepath.Join(sb.TermaConfig, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		sb.T.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(data, &file); err != nil {
		sb.T.Fatal(err)
	}
	profiles := file["profiles"].(map[string]any)
	p, _ := profiles[profile].(map[string]any)
	if p == nil {
		p = map[string]any{"otlp_url": profiles["default"].(map[string]any)["otlp_url"]}
		profiles[profile] = p
	}
	p["organization_id"] = accountOrg
	p["auth_url"], p["api_url"], p["app_url"] = a.srv.URL, a.srv.URL, a.srv.URL
	data, _ = json.Marshal(file)
	sb.writeAbs(path, string(data))
}

func (sb *Sandbox) editProfile(profile string, edit func(map[string]any)) {
	sb.T.Helper()
	path := filepath.Join(sb.TermaConfig, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		sb.T.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(data, &file); err != nil {
		sb.T.Fatal(err)
	}
	p, ok := file["profiles"].(map[string]any)[profile].(map[string]any)
	if !ok {
		sb.T.Fatalf("config.json has no profile %q", profile)
	}
	edit(p)
	data, _ = json.Marshal(file)
	sb.writeAbs(path, string(data))
}

func (sb *Sandbox) profileLane(profile string) string {
	sb.T.Helper()
	data, err := os.ReadFile(filepath.Join(sb.TermaConfig, "config.json"))
	if err != nil {
		sb.T.Fatal(err)
	}
	var file struct {
		Profiles map[string]struct {
			Account         string `json:"account"`
			ServerKeySignIn bool   `json:"server_key_sign_in"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		sb.T.Fatal(err)
	}
	p := file.Profiles[profile]
	if p.ServerKeySignIn {
		return "no_person"
	}
	if p.Account == "" {
		sb.T.Fatalf("config.json's profile %q names no account", profile)
	}
	return p.Account
}

func (sb *Sandbox) profileOrganization(profile string) string {
	sb.T.Helper()
	data, err := os.ReadFile(filepath.Join(sb.TermaConfig, "config.json"))
	if err != nil {
		sb.T.Fatal(err)
	}
	var file struct {
		Profiles map[string]struct {
			OrganizationID string `json:"organization_id"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		sb.T.Fatal(err)
	}
	return file.Profiles[profile].OrganizationID
}

var accountUserInfo = map[string]string{"id": accountUser, "email": "live@terma.test"}

func writeAuthError(w http.ResponseWriter, status int, code, reason, message string) {
	body := map[string]string{"code": code, "message": message}
	if reason != "" {
		body["reason"] = reason
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body})
}

func (a *Account) RefuseDelegation(reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refuseDelegation = reason
}

func (a *Account) serveDelegate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken  string `json:"refresh_token"`
		CodeChallenge string `json:"code_challenge"`
		Label         string `json:"label"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if len(body.CodeChallenge) != 43 {
		writeAuthError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "", "code_challenge must be 43 characters")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if body.RefreshToken != a.desktopRefresh {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "invalid or expired refresh token")
		return
	}
	if a.refuseDelegation != "" {
		writeAuthError(w, http.StatusForbidden, "PERMISSION_DENIED", a.refuseDelegation, "this session cannot delegate")
		return
	}
	n := a.delegations.Add(1)
	a.desktopRefresh = secretLike(userRefreshPrefix, 0xde5c0+n)
	code := secretLike(userCodePrefix, n)
	a.delegated[code] = delegatedCode{challenge: body.CodeChallenge, label: body.Label, n: n}
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": secretLike(userAccessPrefix, 0xde5c0+n), "refresh_token": a.desktopRefresh,
		"token_type": "Bearer", "expires_in": 3600, "session_id": desktopSession, "family_id": desktopSession, "user": accountUserInfo,
		"code": code, "code_expires_in": 60})
}

func (a *Account) serveDelegatedExchange(w http.ResponseWriter, r *http.Request) bool {
	var body struct {
		GrantType      string `json:"grant_type"`
		Code           string `json:"code"`
		CodeVerifier   string `json:"code_verifier"`
		RedirectPort   *int   `json:"redirect_port"`
		InstallationID string `json:"installation_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.GrantType != "authorization_code" {
		return false
	}
	a.mu.Lock()
	grant, ok := a.delegated[body.Code]
	delete(a.delegated, body.Code)
	a.mu.Unlock()
	sum := sha256.Sum256([]byte(body.CodeVerifier))
	if body.InstallationID == "" {
		writeAuthError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "", "installation_id is required")
		return true
	}
	if !ok || body.RedirectPort == nil || *body.RedirectPort != 0 ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != grant.challenge {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "invalid or expired credentials")
		return true
	}
	n := grant.n
	refresh := secretLike(userRefreshPrefix, 0xc11000+n)
	a.mu.Lock()
	a.issued[refresh] = true
	a.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": a.token, "refresh_token": refresh, "token_type": "Bearer",
		"expires_in": 3600, "session_id": fmt.Sprintf("delegated-%d", n), "family_id": desktopSession, "user": accountUserInfo})
	return true
}

func (a *Account) serveRevoke(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	a.mu.Lock()
	a.revoked = append(a.revoked, body.RefreshToken)
	a.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]string{"enforcement": "ENFORCED"})
}

func (a *Account) RevokedDelegated() (delegated, other int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, token := range a.revoked {
		if a.issued[token] {
			delegated++
		} else {
			other++
		}
	}
	return delegated, other
}

func (a *Account) Delegate(challenge, label string) (string, error) {
	a.mu.Lock()
	refresh := a.desktopRefresh
	a.mu.Unlock()
	req, _ := json.Marshal(map[string]string{"refresh_token": refresh, "code_challenge": challenge, "label": label})
	resp, err := http.Post(a.srv.URL+"/v1/auth/user/delegate", "application/json", bytes.NewReader(req))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Code  string `json:"code"`
		Error struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK || out.Code == "" {
		return "", fmt.Errorf("delegate: HTTP %d %s %s, %v", resp.StatusCode, out.Error.Code, out.Error.Reason, err)
	}
	return out.Code, nil
}
