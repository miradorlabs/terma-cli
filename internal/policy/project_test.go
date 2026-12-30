package policy

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/serverkey"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func TestClassifyByStatusAndReason(t *testing.T) {
	t.Parallel()
	refusal := func(status int, reason string) *api.Error {
		return &api.Error{StatusCode: status, Reason: reason, Message: "ORG_NOT_ACCESSIBLE PROJECT_NOT_FOUND SIGN_IN_RETIRED"}
	}
	for _, tc := range []struct {
		name string
		err  error
		want routing.ErrorClass
	}{
		{"nil error", nil, ""},
		{"403 ORG_NOT_ACCESSIBLE", refusal(403, api.ReasonOrgNotAccessible), routing.OrgAccessLost},
		{"wrapped 403 ORG_NOT_ACCESSIBLE", fmt.Errorf("fetch: %w", refusal(403, api.ReasonOrgNotAccessible)), routing.OrgAccessLost},
		{"403 PROJECT_NOT_FOUND", fmt.Errorf("fetch: %w", refusal(403, api.ReasonProjectNotFound)), routing.Terminal},
		{"404 PROJECT_NOT_FOUND is transient", refusal(404, api.ReasonProjectNotFound), routing.Transient},
		{"403 AUTHORIZATION_UNAVAILABLE is transient", refusal(403, api.ReasonAuthorizationUnavailable), routing.Transient},
		{"bare 403 is transient", refusal(403, ""), routing.Transient},
		{"401 with ORG_NOT_ACCESSIBLE is sign_in", refusal(401, api.ReasonOrgNotAccessible), routing.SignIn},
		{"bare 401 is sign_in", refusal(401, ""), routing.SignIn},
		{"a web page's 401 is transient", &api.Error{StatusCode: 401, WebPage: true}, routing.Transient},
		{"SIGN_IN_RETIRED error", auth.ErrSignInRetired, routing.SignIn},
		{"403 SIGN_IN_RETIRED api error", refusal(403, api.ReasonSignInRetired), routing.SignIn},
		{"no login on file", auth.ErrNotLoggedIn, routing.SignIn},
		{"login from another environment", &auth.ErrWrongEnvironment{IssuedBy: "a", ConfiguredAs: "b"}, routing.SignIn},
		{"account mismatch is sign_in", ErrCredentialAccount, routing.SignIn},
		{"5xx is transient", refusal(503, ""), routing.Transient},
		{"429 is transient", refusal(429, ""), routing.Transient},
		{"network error is transient", errors.New("dial tcp: connection refused"), routing.Transient},
		{"project from another environment is transient", ErrOtherEnvironment, routing.Transient},
	} {
		if got := Classify(tc.err); got != tc.want {
			t.Errorf("%s: Classify = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFetchProjectUsesSingleUserToken(t *testing.T) {
	var mu sync.Mutex
	var bearer, named string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		bearer = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		named = r.URL.Query().Get("project_id")
		mu.Unlock()
		fmt.Fprint(w, `{"policy":{"version":"2.0","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":true},"per_repository":{"repositories":["github.com/acme/*"]}}},"revision":7,"updated_at":"2026-11-13T12:00:00Z"}`)
	}))
	defer srv.Close()

	cfg := setUp(t, "")
	cfg.AuthURL = srv.URL
	cred := &auth.Credential{
		AccessToken: "user-token-fixture",
		AuthURL:     srv.URL,
		SessionID:   "sess-1",
		UserID:      "user-1",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, cred); err != nil {
		t.Fatal(err)
	}
	cfg.Account = cred.Account()
	settings, _ := os.ReadFile(config.Path(cfg.Dir))

	seedPol := config.Policy{Mode: config.ModeRepo, ProjectID: "project-b", OrganizationID: "org_b", AuthURL: srv.URL, Revision: 5, FetchedAt: time.Now().UTC()}
	var enrID string
	st, err := routing.Create(cfg.StateDir, cfg.ProfileName, cfg.Account, func(s *routing.State) error {
		var selErr error
		enrID, selErr = s.Select(routing.Project{OrganizationID: "org_b", AuthURL: srv.URL, ProjectID: "project-b", Policy: seedPol})
		return selErr
	})
	if err != nil {
		t.Fatal(err)
	}
	tm, ok := st.Project(enrID)
	if !ok {
		t.Fatalf("missing project %s", enrID)
	}
	if err := routing.StoreProjectPolicy(cfg.StateDir, tm); err != nil {
		t.Fatal(err)
	}

	r, err := (Source{}).RefreshProject(t.Context(), cfg, st.Account, tm)
	if err != nil || r.Policy == nil || r.Epoch != 0 || r.EnrollmentID != enrID || r.At.IsZero() {
		t.Fatalf("RefreshProject = %+v, %v", r, err)
	}
	mu.Lock()
	gotBearer, gotNamed := bearer, named
	mu.Unlock()
	if gotBearer != "user-token-fixture" || gotNamed != "project-b" {
		t.Fatalf("asked with %q for %q, want user token for project-b", gotBearer, gotNamed)
	}
	p := *r.Policy
	if !p.Wildcards || p.ProjectID != "project-b" || p.OrganizationID != "org_b" || p.AuthURL != srv.URL || p.Revision != 7 || !p.IncludePrompts || p.IncludeToolContent {
		t.Fatalf("policy = %+v", p)
	}
	if stored, ok, err := config.ReadPolicy(cfg.StateDir, "project-b"); err != nil || !ok || stored.Revision != 5 {
		t.Fatalf("RefreshProject prematurely overwrote policy file: %+v, %v, %v", stored, ok, err)
	}
	var changed bool
	committed, err := routing.Update(cfg.StateDir, cfg.ProfileName, st.Expect(), func(s *routing.State) error {
		var applyErr error
		changed, applyErr = s.ApplyRefresh(r)
		return applyErr
	})
	if err != nil || !changed {
		t.Fatalf("routing.Update(ApplyRefresh) = %v, %v", changed, err)
	}
	committedProject, ok := committed.Project(enrID)
	if !ok {
		t.Fatalf("missing committed project %s", enrID)
	}
	if err := routing.StoreProjectPolicy(cfg.StateDir, committedProject); err != nil {
		t.Fatal(err)
	}
	if stored, ok, err := config.ReadPolicy(cfg.StateDir, "project-b"); err != nil || !ok || stored.Revision != 7 {
		t.Fatalf("StoreProjectPolicy did not write policy: %+v, %v, %v", stored, ok, err)
	}
	if after, _ := os.ReadFile(config.Path(cfg.Dir)); !bytes.Equal(after, settings) {
		t.Fatalf("StoreProjectPolicy rewrote config.json:\n%s", after)
	}
}

func TestFetchProjectFailsClosed(t *testing.T) {
	var asked atomic.Int32
	var mu sync.Mutex
	reason := "ORG_NOT_ACCESSIBLE"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		mu.Lock()
		cur := reason
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, `{"error":{"code":"PERMISSION_DENIED","reason":%q,"message":"no access"}}`, cur)
	}))
	defer srv.Close()

	cfg := setUp(t, "")
	cfg.AuthURL = srv.URL
	tm := routing.Project{EnrollmentID: "e", OrganizationID: "org_b", AuthURL: srv.URL, ProjectID: "project-b"}
	aliceAcct := auth.AccountKey(srv.URL, "alice")
	bobAcct := auth.AccountKey(srv.URL, "bob")

	r, err := (Source{}).RefreshProject(t.Context(), cfg, aliceAcct, tm)
	if err == nil || r.Failure != routing.SignIn || r.Policy != nil || asked.Load() != 0 {
		t.Fatalf("signed out: %+v, %v, asked=%d", r, err, asked.Load())
	}

	alice := &auth.Credential{
		AccessToken: "alice-token-fixture",
		AuthURL:     srv.URL,
		SessionID:   "sess-a",
		UserID:      "alice",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, alice); err != nil {
		t.Fatal(err)
	}

	otherEnvProject := routing.Project{EnrollmentID: "e", OrganizationID: "org_a", AuthURL: "https://auth.elsewhere", ProjectID: "project-a"}
	r, err = (Source{}).RefreshProject(t.Context(), cfg, aliceAcct, otherEnvProject)
	if !errors.Is(err, ErrOtherEnvironment) || r.Failure != routing.Transient || asked.Load() != 0 {
		t.Fatalf("other environment project: %+v, %v, asked=%d", r, err, asked.Load())
	}

	for _, badAcct := range []string{"", sendas.NoPersonLane} {
		r, err = (Source{}).RefreshProject(t.Context(), cfg, badAcct, tm)
		if !errors.Is(err, ErrCredentialAccount) || r.Failure != routing.SignIn || asked.Load() != 0 {
			t.Fatalf("account %q: %+v, %v, asked=%d", badAcct, r, err, asked.Load())
		}
	}

	r, err = (Source{}).RefreshProject(t.Context(), cfg, bobAcct, tm)
	if !errors.Is(err, ErrCredentialAccount) || r.Failure != routing.SignIn || asked.Load() != 0 {
		t.Fatalf("account mismatch: %+v, %v, asked=%d", r, err, asked.Load())
	}

	r, err = (Source{}).RefreshProject(t.Context(), cfg, alice.Account(), tm)
	if err == nil || r.Failure != routing.OrgAccessLost || asked.Load() != 1 {
		t.Fatalf("403 ORG_NOT_ACCESSIBLE: %+v, %v, asked=%d", r, err, asked.Load())
	}

	mu.Lock()
	reason = "PROJECT_NOT_FOUND"
	mu.Unlock()
	r, err = (Source{}).RefreshProject(t.Context(), cfg, alice.Account(), tm)
	if err == nil || r.Failure != routing.Terminal || asked.Load() != 2 {
		t.Fatalf("403 PROJECT_NOT_FOUND: %+v, %v, asked=%d", r, err, asked.Load())
	}

	otherCred := &auth.Credential{
		AccessToken: "other-env-token",
		AuthURL:     "https://auth.elsewhere",
		SessionID:   "sess-o",
		UserID:      "alice",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, otherCred); err != nil {
		t.Fatal(err)
	}
	r, err = (Source{}).RefreshProject(t.Context(), cfg, otherCred.Account(), tm)
	if err == nil || r.Failure != routing.SignIn || asked.Load() != 2 {
		t.Fatalf("wrong-environment credential: %+v, %v, asked=%d", r, err, asked.Load())
	}
}

func TestFetchProjectRefusesStateAccountMismatchDespiteMatchingConfig(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":{"code":"PERMISSION_DENIED","reason":"ORG_NOT_ACCESSIBLE","message":"no access"}}`)
	}))
	defer srv.Close()

	cfg := setUp(t, "")
	cfg.AuthURL = srv.URL
	bob := &auth.Credential{
		AccessToken: "bob-token-fixture",
		AuthURL:     srv.URL,
		SessionID:   "sess-b",
		UserID:      "bob",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, bob); err != nil {
		t.Fatal(err)
	}
	cfg.Account = bob.Account()

	aliceAccount := auth.AccountKey(srv.URL, "alice")
	tm := routing.Project{EnrollmentID: "e", OrganizationID: "org_a", AuthURL: srv.URL, ProjectID: "project-a"}

	if _, err := (Source{}).FetchProject(t.Context(), cfg, aliceAccount, tm); !errors.Is(err, ErrCredentialAccount) || asked.Load() != 0 {
		t.Fatalf("FetchProject with Bob cred+config against Alice state: err=%v, asked=%d", err, asked.Load())
	}
	r, err := (Source{}).RefreshProject(t.Context(), cfg, aliceAccount, tm)
	if !errors.Is(err, ErrCredentialAccount) || r.Failure != routing.SignIn || asked.Load() != 0 {
		t.Fatalf("RefreshProject with Bob cred+config against Alice state: %+v, %v, asked=%d", r, err, asked.Load())
	}
}

func TestFetchProject404ProjectNotFoundIsTransient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"code":"NOT_FOUND","reason":"PROJECT_NOT_FOUND","message":"not found"}}`)
	}))
	defer srv.Close()

	cfg := setUp(t, "")
	cfg.AuthURL = srv.URL
	cred := &auth.Credential{
		AccessToken: "user-token-fixture",
		AuthURL:     srv.URL,
		SessionID:   "sess-404",
		UserID:      "alice",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, cred); err != nil {
		t.Fatal(err)
	}
	cfg.Account = cred.Account()
	if !routing.ValidAccount(cfg.Account) {
		t.Fatalf("routing.ValidAccount rejected auth.AccountKey %q", cfg.Account)
	}
	r, err := (Source{}).RefreshProject(t.Context(), cfg, cred.Account(), routing.Project{EnrollmentID: "e", OrganizationID: "org_b", AuthURL: srv.URL, ProjectID: "project-b"})
	if err == nil || r.Failure != routing.Transient {
		t.Fatalf("404 PROJECT_NOT_FOUND: %+v, %v, want Transient", r, err)
	}
}

func TestFetchProjectWithServerKey(t *testing.T) {
	var mu sync.Mutex
	var bearer, queryProject string
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		mu.Lock()
		bearer = r.Header.Get("Authorization")
		queryProject = r.URL.Query().Get("project_id")
		mu.Unlock()
		fmt.Fprint(w, `{"policy":{"version":"1.1","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"per_repository":{"repositories":["github.com/acme/api"]}}},"revision":1,"updated_at":"2026-11-13T12:00:00Z"}`)
	}))
	defer srv.Close()

	key := serverkey.Display + "project"
	cfg := setUp(t, "")
	cfg.AuthURL, cfg.ServerKeySignIn, cfg.ServerKeyAuthURL, cfg.Project = srv.URL, true, srv.URL, "project-a"
	if err := keystore.Set(cfg.Dir, "project-a", key, keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}

	projectA := routing.Project{EnrollmentID: "e1", OrganizationID: "org_a", AuthURL: srv.URL, ProjectID: "project-a"}
	for _, badAcct := range []string{"", auth.AccountKey(srv.URL, "alice")} {
		if _, err := (Source{}).FetchProject(t.Context(), cfg, badAcct, projectA); !errors.Is(err, ErrCredentialAccount) || asked.Load() != 0 {
			t.Fatalf("server-key with account %q: err=%v, asked=%d", badAcct, err, asked.Load())
		}
		if r, err := (Source{}).RefreshProject(t.Context(), cfg, badAcct, projectA); !errors.Is(err, ErrCredentialAccount) || r.Failure != routing.SignIn || asked.Load() != 0 {
			t.Fatalf("RefreshProject server-key with account %q: %+v, %v, asked=%d", badAcct, r, err, asked.Load())
		}
	}

	if _, err := (Source{}).FetchProject(t.Context(), cfg, sendas.NoPersonLane, routing.Project{EnrollmentID: "e2", OrganizationID: "org_a", AuthURL: srv.URL, ProjectID: "project-b"}); err == nil || asked.Load() != 0 {
		t.Fatalf("other project on server-key profile: err=%v, asked=%d", err, asked.Load())
	}

	p, err := (Source{}).FetchProject(t.Context(), cfg, sendas.NoPersonLane, projectA)
	mu.Lock()
	gotBearer, gotQuery := bearer, queryProject
	mu.Unlock()
	if err != nil || gotBearer != "Bearer "+key || gotQuery != "" || p.ProjectID != "project-a" || p.Wildcards {
		t.Fatalf("FetchProject = %+v, %v, bearer=%q, query=%q", p, err, gotBearer, gotQuery)
	}
}

func TestFetchProjectUnderStub(t *testing.T) {
	cfg := setUp(t, `{"mode":"repo","repositories":["github.com/acme/api"],"include_prompts":true}`)
	p, err := (Source{}).FetchProject(t.Context(), cfg, sendas.NoPersonLane, routing.Project{EnrollmentID: "e", OrganizationID: org, AuthURL: authURL, ProjectID: "project-x"})
	if err != nil || p.ProjectID != "project-x" || p.OrganizationID != org || p.AuthURL != authURL || p.FetchedAt.IsZero() {
		t.Fatalf("FetchProject = %+v, %v", p, err)
	}
}
