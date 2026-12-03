package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

const releasedTerma = "0.3.3"

func ensureReleasedTerma(version string) (string, error) {
	if err := CheckPathName("terma version", version); err != nil {
		return "", err
	}
	path := filepath.Join(versionsDir(), "terma", version, "terma")
	if fileExists(path) {
		return abs(path), nil
	}
	asset := fmt.Sprintf("terma_%s_%s.tar.gz", map[string]string{"darwin": "Darwin", "linux": "Linux"}[runtime.GOOS],
		map[string]string{"arm64": "arm64", "amd64": "x86_64"}[runtime.GOARCH])
	base := "https://github.com/miradorlabs/terma-cli/releases/download/v" + version + "/"
	sums, err := fetch(base + "checksums.txt")
	if err != nil {
		return "", err
	}
	want := ""
	for line := range strings.Lines(string(sums)) {
		if sum, name, ok := strings.Cut(strings.TrimSpace(line), "  "); ok && name == asset {
			want = sum
		}
	}
	if want == "" {
		return "", fmt.Errorf("terma %s: no %s in checksums.txt", version, asset)
	}
	archive, err := fetch(base + asset)
	if err != nil {
		return "", err
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != want {
		return "", fmt.Errorf("terma %s: %s checksum mismatch", version, asset)
	}
	bin, err := untarFile(archive, "terma")
	if err != nil {
		return "", fmt.Errorf("terma %s: %w", version, err)
	}
	if err := writeBuild(path, bin); err != nil {
		return "", err
	}
	return abs(path), nil
}

func untarFile(archive []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	r := tar.NewReader(gz)
	for {
		h, err := r.Next()
		if err != nil {
			return nil, fmt.Errorf("no %s in the archive: %w", name, err)
		}
		if h.Name == name && h.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(r, 256<<20))
		}
	}
}

const (
	teamOrg       = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	teamProject   = "66666666-6666-4666-8666-666666666666"
	teamNeighbour = "77777777-7777-4777-8777-777777777777"
)

var (
	cliAccessPrefix  = "ter" + "_cli_"
	cliRefreshPrefix = "ter" + "_clr_"
	cliCodePrefix    = "ter" + "_cod_"
	serverKeyPrefix  = "ter" + "_srv_"
)

type release033Account struct {
	sb           *Sandbox
	token        string
	desktop      string
	mu           sync.Mutex
	codes        map[string]string
	cliRevokes   atomic.Int32
	mints        atomic.Int32
	incompatible atomic.Bool
}

func newRelease033Account(sb *Sandbox) *release033Account {
	return &release033Account{sb: sb, token: secretLike(cliAccessPrefix, 0x33), desktop: secretLike(cliRefreshPrefix, 0xde5c0),
		codes: map[string]string{}}
}

var teamOrganization = map[string]string{"id": teamOrg, "name": "Acme", "type": "team"}

func (l *release033Account) serve(w http.ResponseWriter, r *http.Request) bool {
	bearer := r.Header.Get("Authorization")
	switch {
	case r.URL.Path == "/v1/auth/cli/delegate":
		l.serveDelegate(w, r)
	case r.URL.Path == "/v1/auth/cli/token":
		l.serveExchange(w, r)
	case bearer == "Bearer "+l.token:
		l.serveTeams(w, r)
	case bearer == personBearer() && r.URL.Path == "/v1/organizations" && l.incompatible.Load():
		_ = json.NewEncoder(w).Encode(map[string]any{"organizations": []map[string]any{
			{"id": accountOrg, "name": "Live", "role": "admin", "type": "personal"},
			{"id": teamOrg, "name": "Acme", "role": "member", "type": "team"}}})
	default:
		switch r.URL.Path {
		case "/v1/auth/user/delegate", "/v1/auth/user/token", "/v1/auth/user/revoke", "/v1/whoami", "/v1/organizations", "/v1/projects", "/v1/policy":
			return false
		}
		l.sb.T.Errorf("the fake account has no %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
	return true
}

func (l *release033Account) serveTeams(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/auth/cli/revoke":
		l.cliRevokes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	case "/v1/whoami":
		_ = json.NewEncoder(w).Encode(map[string]any{"organization_id": teamOrg, "auth_type": "cli_token", "user_id": accountUser, "email": "live@terma.test"})
	case "/v1/organizations":
		_ = json.NewEncoder(w).Encode(map[string]any{"organizations": []map[string]any{{"id": teamOrg, "name": "Acme", "role": "member", "type": "team"}}})
	case "/v1/projects":
		_ = json.NewEncoder(w).Encode(map[string]any{"projects": []map[string]any{
			{"id": teamProject, "name": "Web", "organization_id": teamOrg},
			{"id": teamNeighbour, "name": "API", "organization_id": teamOrg}}})
	case "/v1/api-keys/server":
		var body struct {
			ProjectID string `json:"project_id"`
			Name      string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := l.mints.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"key": secretLike(serverKeyPrefix, n),
			"server_key": map[string]any{"id": fmt.Sprint(n), "project_id": body.ProjectID, "name": body.Name, "key_prefix": serverKeyPrefix}})
	case "/v1/policy":
		repos, _ := json.Marshal(l.sb.Repositories)
		fmt.Fprintf(w, `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":%s},"git_hooks":true,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-09-30T12:27:05Z"}`, repos)
	default:
		l.sb.T.Errorf("terma %s asked the fake account for %s %s", releasedTerma, r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

func (l *release033Account) serveDelegate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken  string `json:"refresh_token"`
		CodeChallenge string `json:"code_challenge"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	l.mu.Lock()
	defer l.mu.Unlock()
	if body.RefreshToken != l.desktop || len(body.CodeChallenge) != 43 {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "invalid or expired refresh token")
		return
	}
	code := secretLike(cliCodePrefix, int32(len(l.codes)+1))
	l.codes[code] = body.CodeChallenge
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": secretLike(cliAccessPrefix, 0xde5c0), "refresh_token": l.desktop,
		"token_type": "Bearer", "expires_in": 3600, "session_id": "desktop", "organization": teamOrganization,
		"user": accountUserInfo, "code": code, "code_expires_in": 60})
}

func (l *release033Account) serveExchange(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GrantType    string `json:"grant_type"`
		Code         string `json:"code"`
		CodeVerifier string `json:"code_verifier"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	l.mu.Lock()
	challenge, ok := l.codes[body.Code]
	delete(l.codes, body.Code)
	l.mu.Unlock()
	sum := sha256.Sum256([]byte(body.CodeVerifier))
	if body.GrantType != "authorization_code" || !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "invalid or expired credentials")
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": l.token, "refresh_token": secretLike(cliRefreshPrefix, 0x33),
		"token_type": "Bearer", "expires_in": 3600, "session_id": "delegated", "organization": teamOrganization, "user": accountUserInfo})
}

func (l *release033Account) delegate(request map[string]any) string {
	challenge, _ := request["challenge"].(string)
	req, _ := json.Marshal(map[string]string{"refresh_token": l.desktop, "code_challenge": challenge, "label": "Terma Desktop"})
	resp, err := http.Post(l.sb.account.srv.URL+"/v1/auth/cli/delegate", "application/json", bytes.NewReader(req))
	if err != nil {
		l.sb.T.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Code == "" {
		l.sb.T.Fatalf("delegate for terma %s: HTTP %d, %v", releasedTerma, resp.StatusCode, err)
	}
	return out.Code
}
