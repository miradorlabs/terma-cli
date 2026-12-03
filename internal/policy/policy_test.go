package policy

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
)

const (
	org     = "org_a"
	authURL = "https://auth.example"
	project = "t1"
	refused = `{"mode":"bogus"}`
)

func setUp(t *testing.T, stub string) *config.Config {
	t.Helper()
	t.Setenv("TERMA_POLICY_STUB", stub)
	return &config.Config{Dir: t.TempDir(), StateDir: t.TempDir(), ProfileName: config.DefaultProfile, OrganizationID: org, AuthURL: authURL, ProjectID: project}
}

func cache(cfg *config.Config, fetched time.Time) config.Policy {
	cfg.Policy = config.Policy{Mode: config.ModeRepo, ProjectID: project, OrganizationID: org, AuthURL: authURL, FetchedAt: fetched}
	return cfg.Policy
}

func TestRefreshStoresThePolicyForItsProject(t *testing.T) {
	cfg := setUp(t, `{"mode":"repo","include_prompts":true}`)
	if err := config.UpdateProfile(cfg.Dir, cfg.ProfileName, func(p *config.Profile) { p.OrganizationID, p.Project = org, project }); err != nil {
		t.Fatal(err)
	}
	settings, err := os.ReadFile(config.Path(cfg.Dir))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := (Source{}).Refresh(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	stored, ok, err := config.ReadPolicy(cfg.StateDir, project)
	if err != nil || !ok || stored.ProjectID != project || stored.OrganizationID != org || stored.AuthURL != authURL || !stored.IncludePrompts {
		t.Fatalf("stored %+v", stored)
	}
	if after, err := os.ReadFile(config.Path(cfg.Dir)); err != nil || !bytes.Equal(after, settings) {
		t.Fatalf("a refresh rewrote config.json:\n%s", after)
	}
}

func TestCurrentKeepsTheLastValidatedPolicy(t *testing.T) {
	cfg := setUp(t, refused)
	fresh := cache(cfg, time.Now())
	if got, err := (Source{}).Current(t.Context(), cfg, project); err != nil || !got.FetchedAt.Equal(fresh.FetchedAt) {
		t.Fatalf("fresh: %+v, %v", got, err)
	}

	cfg = setUp(t, refused)
	stale := cache(cfg, time.Now().Add(-time.Hour))
	if got, err := (Source{}).Current(t.Context(), cfg, project); err != nil || !got.FetchedAt.Equal(stale.FetchedAt) {
		t.Fatalf("stale with a failed refresh: %+v, %v", got, err)
	}

	cfg = setUp(t, refused)
	cache(cfg, time.Now().Add(-config.MaxPolicyAge-time.Hour))
	if got, err := (Source{}).Current(t.Context(), cfg, project); err == nil {
		t.Fatalf("expired with a failed refresh: %+v", got)
	}

	cfg = setUp(t, refused)
	if got, err := (Source{}).Current(t.Context(), cfg, project); err == nil {
		t.Fatalf("never validated: %+v", got)
	}
}

func TestFetchUsesTheProfilesCredential(t *testing.T) {
	var bearer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		named := r.URL.Query().Get("project_id")
		if r.URL.Path != "/v1/policy" || strings.HasPrefix(bearer, "ter_srv_") != (named == "") || named != "" && named != project {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"policy":{"version":"1.0","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"global":{}}},"revision":1,"updated_at":"2026-09-30T12:27:05Z"}`)
	}))
	defer srv.Close()
	cfg := setUp(t, "")
	cfg.AuthURL = srv.URL
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, &auth.Credential{AccessToken: "ter_cli_login", AuthURL: srv.URL, SessionID: "s-1", UserID: "u-1", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := keystore.Set(cfg.Dir, project, "ter_srv_project", keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}

	cfg.ServerKeySignIn, cfg.ServerKeyAuthURL, cfg.Project = true, srv.URL, project
	if err := (Source{}).Refresh(t.Context(), cfg); err != nil || bearer != "ter_srv_project" {
		t.Fatalf("server-key profile: %v, sent %q", err, bearer)
	}
	if stored, ok, err := config.ReadPolicy(cfg.StateDir, project); err != nil || !ok || stored.ProjectID != project || !stored.Global() {
		t.Fatalf("stored %+v, %v, %v", stored, ok, err)
	}

	var disclosed atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		disclosed.Store(r.Header.Get("Authorization") != "")
		fmt.Fprint(w, `{"policy":null}`)
	}))
	defer elsewhere.Close()
	moved := *cfg
	moved.AuthURL = elsewhere.URL
	if _, err := (Source{}).Fetch(t.Context(), &moved); err == nil || disclosed.Load() {
		t.Fatalf("server-key profile pointed elsewhere: %v, key sent there: %v", err, disclosed.Load())
	}

	cfg.ServerKeySignIn, cfg.APIKey = false, "ter_srv_env"
	if _, err := (Source{}).Fetch(t.Context(), cfg); err != nil || bearer != "ter_cli_login" {
		t.Fatalf("login profile under TERMA_API_KEY: %v, sent %q", err, bearer)
	}
}

func TestFetchWithoutTheServerKeyNamesSetup(t *testing.T) {
	cfg := setUp(t, "")
	cfg.ServerKeySignIn, cfg.ServerKeyAuthURL, cfg.Project = true, cfg.AuthURL, project
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, &auth.Credential{AccessToken: "a", AuthURL: authURL, SessionID: "s-1", UserID: "u-1", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := (Source{}).Fetch(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "no server key") || !strings.Contains(err.Error(), "terma setup") {
		t.Fatalf("Fetch = %v", err)
	}
}

func TestFetchWithAServerKeyRefusesAnotherProject(t *testing.T) {
	var asked int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		fmt.Fprint(w, `{"policy":{"version":"1.0","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"global":{}}},"revision":1,"updated_at":"2026-09-30T12:27:05Z"}`)
	}))
	defer srv.Close()
	cfg := setUp(t, "")
	cfg.AuthURL, cfg.OrganizationID, cfg.Project, cfg.ServerKeySignIn = srv.URL, "org_b", "project-b", true
	for id, key := range map[string]string{project: "ter_srv_a", "project-b": "ter_srv_b"} {
		if err := keystore.Set(cfg.Dir, id, key, keystore.Hosts{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := (Source{}).Refresh(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "project-b") || asked != 0 {
		t.Fatalf("Refresh of project A = %v, %d policies asked for", err, asked)
	}
	if stored, ok, err := config.ReadPolicy(cfg.StateDir, project); err != nil || ok {
		t.Fatalf("stored for project A: %+v, %v, %v", stored, ok, err)
	}
}

func TestFetchNeedsAnOrganization(t *testing.T) {
	cfg := setUp(t, "")
	cfg.OrganizationID = ""
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, &auth.Credential{AccessToken: "a", AuthURL: authURL, SessionID: "s-1", UserID: "u-1", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := (Source{}).Fetch(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "terma setup") {
		t.Fatalf("Fetch = %v", err)
	}
}
