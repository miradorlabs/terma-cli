package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestPersonalOrganizationIsTheOnlyOneUsed(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	t.Setenv("TERMA_POLICY_STUB", "")
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	shared := organization{ID: "33333333-3333-4333-8333-333333333333", Name: "Personal", Role: "admin", Type: "shared"}
	f.orgs = []organization{orgB(), shared, orgA()}
	disc, err := discoverHere(t)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if disc.org.ID != orgA().ID || len(disc.teams) != len(projectsIn(orgA().ID)) {
		t.Fatalf("discovered %s with %d projects, want only the personal workspace %s", disc.org.ID, len(disc.teams), orgA().ID)
	}
	for _, dt := range disc.teams {
		if dt.team.OrganizationID != orgA().ID {
			t.Fatalf("a project outside the personal workspace was discovered: %+v", dt.team)
		}
	}

	f.orgs = []organization{orgB(), shared}
	if _, err := discoverHere(t); !errors.Is(err, errNoPersonalAccount) {
		t.Fatalf("no personal workspace = %v, want errNoPersonalAccount", err)
	}
	second := orgA()
	second.ID = "44444444-4444-4444-8444-444444444444"
	f.orgs = []organization{orgA(), second}
	if _, err := discoverHere(t); err == nil || !strings.Contains(err.Error(), "several personal workspaces") {
		t.Fatalf("two personal workspaces = %v, want a refusal", err)
	}
}

func TestDefaultProjectIsPersonal(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	t.Setenv("TERMA_POLICY_STUB", "")
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	web, api := projectsIn(orgA().ID)[0], projectsIn(orgA().ID)[1]
	web.IsDefault = true
	f.projects = map[string][]project{orgA().ID: {web, api}}
	f.policyBodies = map[string]string{
		web.ID: `{"is_default":true,"policy":{"version":"1.1","terma":{"global":{},"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		api.ID: `{"policy":{"version":"1.1","terma":{"global":{},"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	disc, err := discoverHere(t)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for _, dt := range disc.teams {
		switch dt.team.TeamID {
		case web.ID:
			if !dt.team.Personal || !dt.team.Policy.Global() {
				t.Fatalf("the default project is not Personal with its global policy: %+v", dt.team)
			}
		case api.ID:
			if dt.team.Personal || dt.team.Policy.Global() {
				t.Fatalf("another project kept a global policy or became Personal: %+v", dt.team)
			}
		}
	}

	web.IsDefault = false
	f.projects = map[string][]project{orgA().ID: {web, api}}
	disc, err = discoverHere(t)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if i := slices.IndexFunc(disc.teams, func(dt discoveredTeam) bool { return dt.team.TeamID == web.ID }); i < 0 || !disc.teams[i].team.Personal {
		t.Fatalf("the policy response's is_default did not mark the default project: %+v", disc.teams)
	}
}

func signInHere(t *testing.T, opts signInOptions, wait time.Duration) (*auth.Credential, string, error) {
	t.Helper()
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(""))
	cred, err := testApp.signIn(cmd, cfg, opts)
	return cred, out.String(), err
}

func discoverHere(t *testing.T) (*setupDiscovery, error) {
	t.Helper()
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cred, err := auth.LoadCredential(testApp.dir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	return testApp.discoverSetup(context.Background(), cmd, cfg, cred, "")
}

func TestSignInReusesAWorkingSession(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}

	cred, out, err := signInHere(t, signInOptions{noBrowser: true}, 10*time.Second)
	if err != nil {
		t.Fatalf("sign-in: %v\n%s", err, out)
	}
	if cred.UserID != "u-1" || strings.Contains(out, "Open this URL") {
		t.Fatalf("sign-in should reuse the stored session without a browser:\n%s", out)
	}
	if f.whoamis.Load() != 1 {
		t.Fatalf("the session should be verified exactly once, got %d whoami calls", f.whoamis.Load())
	}
}

func TestDiscoverOrganizationsKeepsTheChoiceWhenUnavailable(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		p.OrganizationID, p.OrganizationName = orgA().ID, "Acme"
		p.Team = projectsIn(orgA().ID)[0].ID
	}); err != nil {
		t.Fatal(err)
	}
	f.orgsDown = true
	if _, err := discoverHere(t); err == nil {
		t.Fatal("an unavailable organization list must be an error")
	}
	if p := mustProfile(t); p.OrganizationID != orgA().ID || p.Team == "" {
		t.Fatalf("a retryable answer dropped the choice: %+v", p)
	}
}

func mustProfile(t *testing.T) *config.Profile {
	t.Helper()
	file, err := config.LoadFile(testApp.dir)
	if err != nil {
		t.Fatal(err)
	}
	return file.Profiles[config.DefaultProfile]
}

func TestSignInDropsADeadSession(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	f.deadToken = fakeUserToken("u-1")

	_, out, err := signInHere(t, signInOptions{noBrowser: true}, 2*time.Second)
	if err == nil {
		t.Fatalf("a dead session should fall through to the browser, which the deadline cuts short:\n%s", out)
	}
	if !strings.Contains(out, "Open this URL") || !strings.Contains(out, "protocol=user") || strings.Contains(out, "org=") {
		t.Fatalf("the browser handoff should have started for a user session:\n%s", out)
	}
	if _, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != auth.ErrNotLoggedIn {
		t.Fatalf("the dead session should be forgotten, got %v", err)
	}
}

func TestStoreLoginEndsTheReplacedSessionAfterStoring(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	old := storedSession(f)
	if err := saveSignIn(testApp.dir, old); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	fresh := storedSession(f)
	fresh.RefreshToken, fresh.SessionID = refreshTokenPrefix+"fresh", "s-fresh"
	if err := testApp.storeLogin(context.Background(), cfg, fresh, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.revokedTokens(); len(got) != 1 || got[0] != old.RefreshToken {
		t.Fatalf("revoked %d tokens, want the replaced session's refresh token alone", len(got))
	}
	if stored, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != nil || stored.SessionID != "s-fresh" {
		t.Fatalf("stored %+v, %v; want the new sign-in", stored, err)
	}
}

func TestStoreLoginRetiresAnOlderTermasSignIns(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := config.UpdateFile(testApp.dir, func(file *config.File) { file.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	legacyA, legacyB := legacyTokenPrefix+orgA().ID, legacyTokenPrefix+orgB().ID
	legacy := map[string]any{"default": map[string]any{"active": orgA().ID, "organizations": map[string]any{
		orgA().ID: map[string]any{"access_token": legacyA, "session_id": "old-a", "auth_url": f.srv.URL, "organization_id": orgA().ID},
		orgB().ID: map[string]any{"access_token": legacyB, "session_id": "old-b", "auth_url": f.srv.URL, "organization_id": orgB().ID},
	}}}
	data, _ := json.Marshal(legacy)
	if err := os.WriteFile(config.LegacyCredentialsPath(testApp.dir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	minted, kept := projectsIn(orgA().ID)[0].ID, projectsIn(orgB().ID)[0].ID
	for _, team := range []string{minted, kept} {
		if err := keystore.Set(testApp.dir, team, testServerKey, keystore.Hosts{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.UpdateProfile(testApp.dir, "headless", func(p *config.Profile) { p.ServerKeySignIn, p.Team = true, kept }); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := testApp.storeLogin(context.Background(), cfg, storedSession(f), nil); err != nil {
		t.Fatal(err)
	}
	got := f.legacyRevokedTokens()
	slices.Sort(got)
	want := []string{legacyA, legacyB}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("revoked %d older sessions, want both, each with its own token", len(got))
	}
	if auth.HasLegacySignIns(testApp.dir) {
		t.Fatal("the older sign-ins should be deleted")
	}
	if key, _ := keystore.Get(testApp.dir, minted); key != "" {
		t.Fatal("a team key an older terma minted should be deleted")
	}
	if key, _ := keystore.Get(testApp.dir, kept); key == "" {
		t.Fatal("a server key a profile signed in with should stay")
	}
}

func TestRevokeSendsTheTokenOnlyToTheConfiguredHost(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		w.Write([]byte(`{"enforcement":"ENFORCED"}`))
	}))
	t.Cleanup(other.Close)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cred := storedSession(f)
	cred.AuthURL = other.URL
	if err := testApp.revokeSession(context.Background(), cfg, cred); err == nil {
		t.Fatal("a session from another host was revoked")
	}
	if n := elsewhere.Load(); n != 0 {
		t.Fatalf("the refresh token went to another host %d times", n)
	}
	if err := testApp.revokeSession(context.Background(), cfg, storedSession(f)); err != nil {
		t.Fatalf("revoke at the configured host: %v", err)
	}
	if got := f.revokedTokens(); len(got) != 1 {
		t.Fatalf("revoked %d at the configured host, want 1", len(got))
	}
}

func TestAnUpdatedMachineIsToldToSignIn(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := os.WriteFile(config.LegacyCredentialsPath(testApp.dir), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	notice := func(name string) string {
		var out bytes.Buffer
		cmd := &cobra.Command{Use: name}
		cmd.SetErr(&out)
		testApp.tellSignInAfterUpdate(cmd, true)
		return out.String()
	}
	if got := notice("status"); !strings.Contains(got, "terma was updated") {
		t.Fatalf("notice = %q, want it to say the update needs a sign-in", got)
	}
	if got := notice("setup"); got != "" {
		t.Fatalf("setup repeated the notice: %q", got)
	}
	if got := testApp.notSignedIn(); !strings.Contains(got, "terma was updated") {
		t.Fatalf("not signed in = %q, want it to say the update needs a sign-in", got)
	}
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if got := notice("status"); got != "" {
		t.Fatalf("a signed-in machine was told to sign in: %q", got)
	}
}

func TestSignOutRevokesTheSession(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := testApp.signOut(cmd); err != nil {
		t.Fatalf("sign out: %v\n%s", err, &out)
	}
	if !strings.Contains(out.String(), "Signed out.") {
		t.Fatalf("sign-out should say so:\n%s", &out)
	}
	if got := f.revokedTokens(); len(got) != 1 || got[0] != storedSession(f).RefreshToken {
		t.Fatalf("the session must be revoked server-side with its refresh token, got %d revokes", len(got))
	}
	if _, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != auth.ErrNotLoggedIn {
		t.Fatalf("the sign-in should be gone: %v", err)
	}
}

func TestSignOutNeverPresentsATokenInDoubt(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cred := storedSession(f)
	cred.RefreshInDoubtSince = time.Now()
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := testApp.signOut(cmd); err != nil {
		t.Fatalf("sign out: %v\n%s", err, &out)
	}
	if f.revokes.Load() != 0 || !strings.Contains(out.String(), "left to expire") {
		t.Fatalf("%d revokes; output:\n%s", f.revokes.Load(), &out)
	}
	if _, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != auth.ErrNotLoggedIn {
		t.Fatalf("the sign-in should be gone: %v", err)
	}
}

func TestReusingASignInRetiresWhatIsLeftOfAnOlderTerma(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := config.UpdateFile(testApp.dir, func(file *config.File) { file.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	here, elsewhere := legacyTokenPrefix+"here", legacyTokenPrefix+"elsewhere"
	legacy := map[string]any{"default": map[string]any{"organizations": map[string]any{
		orgA().ID: map[string]any{"access_token": here, "session_id": "old-a", "auth_url": f.srv.URL, "organization_id": orgA().ID},
		orgB().ID: map[string]any{"access_token": elsewhere, "session_id": "old-b", "auth_url": "https://auth.elsewhere.example", "organization_id": orgB().ID},
	}}}
	data, _ := json.Marshal(legacy)
	if err := os.WriteFile(config.LegacyCredentialsPath(testApp.dir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, out, err := signInHere(t, signInOptions{noBrowser: true}, 10*time.Second); err != nil {
		t.Fatalf("sign-in: %v\n%s", err, out)
	}
	if got := f.legacyRevokedTokens(); !slices.Equal(got, []string{here}) {
		t.Fatalf("revoked %d older sessions, want only the configured host's", len(got))
	}
	if auth.HasLegacySignIns(testApp.dir) {
		t.Fatal("the older sign-ins should be deleted")
	}
}

func TestReuseForgetsARetiredSignIn(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	retired := storedSession(f)
	retired.RetiredAt = time.Now().UTC()
	if err := saveSignIn(testApp.dir, retired); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cred, ok, err := testApp.reuseStoredSession(t.Context(), cfg, nil, nil); ok || err != nil || cred != nil {
		t.Fatalf("reuse = %v, %v; want the browser opened", ok, err)
	}
	if _, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); !errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("the retired sign-in is still stored (%v)", err)
	}
}

func TestReuseRefusesASessionReplacedMeanwhile(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	inner := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/whoami" {
			other := storedSessionOf(f, "u-2")
			if _, err := auth.SaveCredential(testApp.dir, config.DefaultProfile, other); err != nil {
				t.Error(err)
			}
		}
		inner.ServeHTTP(w, r)
	})
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := testApp.reuseStoredSession(t.Context(), cfg, nil, nil); ok || err == nil || !strings.Contains(err.Error(), "signed in again") {
		t.Fatalf("reuse = %v, %v; want it refused", ok, err)
	}
}
