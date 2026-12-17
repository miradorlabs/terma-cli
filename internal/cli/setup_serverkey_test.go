package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const keyPolicy = `{"policy":{"version":"1.0","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":true},` +
	`"per_repository":{"repositories":["github.com/acme/app"]}}},"revision":3,"updated_at":"2026-09-30T12:27:05Z"}`

const rotatedKey = "ter_srv_fedcba9876543210"

func (f *fakeAuth) serveServerKey(w http.ResponseWriter, r *http.Request, key string) {
	project := f.serverKeys[key]
	orgID := orgA().ID
	for _, p := range projectsIn(orgB().ID) {
		if p.ID == project {
			orgID = orgB().ID
			break
		}
	}
	switch {
	case r.URL.Path == "/v1/whoami":
		f.whoamis.Add(1)
		id := map[string]any{"organization_id": orgID, "project_id": project, "auth_type": "server_key"}
		perms, listed := f.keyPermissions[key]
		if !listed {
			perms = map[string]bool{"read": false, "write": false, "ingest": true}
		}
		if perms != nil {
			id["permissions"] = perms
		}
		_ = json.NewEncoder(w).Encode(id)
	case r.URL.Path == "/v1/policy" && r.URL.Query().Has("project_id"):
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"code":"INVALID_ARGUMENT","message":"a server key reads its own project's policy: omit project_id"}}`)
	case r.URL.Path == "/v1/policy":
		f.keyPolicies.Add(1)
		if f.onPolicy != nil && f.onPolicy(w, r) {
			return
		}
		fmt.Fprint(w, cmp.Or(f.policyBody, `{"policy":null}`))
	default:
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":{"code":"PERMISSION_DENIED","message":"not for this key"}}`)
	}
}

func keySandbox(t *testing.T) (*fakeAuth, string) {
	t.Helper()
	gateway := newFakeAuth(t)
	project := "aaaaaaaa-0000-4000-8000-000000000002"
	gateway.serverKeys = map[string]string{testServerKey: project, rotatedKey: project}
	gateway.policyBody = keyPolicy
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	t.Setenv("TERMA_ENV", config.EnvDev)
	t.Setenv("TERMA_API_KEY", testServerKey)
	return gateway, project
}

func setupWithKey(t *testing.T) {
	t.Helper()
	if out, err := runTerma(t, "setup", "--yes", "--harness", "claude"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
}

func refreshAsTheRelay(t *testing.T, project string) {
	t.Helper()
	if err := testApp.relayDeps().Refresher().Refresh(t.Context(), project); err != nil {
		t.Fatalf("the relay's policy refresh: %v", err)
	}
}

func TestSetupWithAServerKey(t *testing.T) {
	gateway, project := keySandbox(t)
	out, err := runTerma(t, "setup", "--yes", "--harness", "claude")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Signed in     server key "+keystore.Mask(testServerKey)) || !strings.Contains(out, "Project       "+project) || strings.Contains(out, "can also") {
		t.Errorf("setup did not say it signed in with the Ingest-only key, for its project, uncautioned:\n%s", out)
	}
	file, err := config.LoadFile(testApp.dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := file.Profiles[config.DefaultProfile]; p == nil || !p.ServerKeySignIn || p.Project != project || p.OrganizationID != orgA().ID || p.Environment != config.EnvDev || p.ServerKeyAuthURL != gateway.srv.URL {
		t.Fatalf("profile = %+v", p)
	}
	if key, err := keystore.Get(testApp.dir, project); err != nil || key != testServerKey {
		t.Fatalf("project key = %q, %v", key, err)
	}
	if _, err := os.Stat(config.CredentialsPath(testApp.dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("setup with a server key wrote user-credentials.json: %v", err)
	}

	t.Setenv("TERMA_API_KEY", "")
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if pol := cfg.Policy; !pol.Validated() || pol.ProjectID != project || pol.OrganizationID != orgA().ID || pol.Revision != 3 || !pol.IncludePrompts || pol.IncludeToolContent {
		t.Fatalf("stored policy = %+v", pol)
	}
	fetched := gateway.keyPolicies.Load()
	refreshAsTheRelay(t, project)
	if gateway.keyPolicies.Load() != fetched+1 {
		t.Fatal("the relay did not refresh the policy with the project's key")
	}
	masked := regexp.QuoteMeta(keystore.Mask(testServerKey))
	doctorOut, _ := runTerma(t, "doctor")
	if !regexp.MustCompile(`signed in +server key ` + masked + ` in ` + orgA().ID + ` \[dev\]\n`).MatchString(doctorOut) {
		t.Errorf("doctor did not count the key as signed in:\n%s", doctorOut)
	}
	statusOut, _ := runTerma(t, "status")
	if !regexp.MustCompile(`Account: +server key `+masked+` in `+orgA().ID).MatchString(statusOut) || strings.Contains(statusOut, "not signed in") {
		t.Errorf("status did not count the key as signed in:\n%s", statusOut)
	}
	if showOut, err := runTerma(t, "config", "show"); err != nil || !regexp.MustCompile(`"auth": "server key `+masked+`"`).MatchString(showOut) {
		t.Errorf("config show: %v\n%s", err, showOut)
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
}

func TestSignOutOfAServerKey(t *testing.T) {
	for _, behindLogin := range []bool{false, true} {
		t.Run(fmt.Sprintf("behind a login %v", behindLogin), func(t *testing.T) {
			gateway, _ := keySandbox(t)
			if behindLogin {
				if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
					t.Fatal(err)
				}
			}
			setupWithKey(t)
			t.Setenv("TERMA_API_KEY", "")
			out, err := runTerma(t, "teardown", "--sign-out", "--yes")
			if err != nil || !strings.Contains(out, "revoke it in the Terma web app") || strings.Contains(out, "Already signed out") {
				t.Fatalf("teardown --sign-out: %v\n%s", err, out)
			}
			if statusOut, err := runTerma(t, "status"); err == nil || err.Error() != errTornDown.Error() {
				t.Errorf("status after signing out of the key: %v\n%s", err, statusOut)
			}
			if doctorOut, _ := runTerma(t, "doctor"); !regexp.MustCompile(`(?m)signed in.*no credential`).MatchString(doctorOut) {
				t.Errorf("doctor after signing out of the key:\n%s", doctorOut)
			}
			if revokes := gateway.revokes.Load(); behindLogin && revokes != 1 || !behindLogin && revokes != 0 {
				t.Errorf("revokes = %d; want the login behind the key revoked, and nothing else", revokes)
			}
			if cred, err := auth.LoadIdentity(testApp.dir, config.DefaultProfile); !errors.Is(err, auth.ErrNotLoggedIn) {
				t.Errorf("a sign-in left after sign-out: %+v, %v", cred, err)
			}
		})
	}
}

func TestSetupWithAServerKeyRefuses(t *testing.T) {
	const (
		unknown     = "ter_srv_ffffffffffffffff"
		mirador     = "mir_srv_0123456789abcdef"
		projectless = "ter_srv_aaaaaaaaaaaaaaaa"
		noIngest    = "ter_srv_bbbbbbbbbbbbbbbb"
		bare        = "ter_srv_cccccccccccccccc"
	)
	project := "aaaaaaaa-0000-4000-8000-000000000002"
	other := projectsIn(orgA().ID)[0].ID
	for _, tc := range []struct {
		name, key string
		args      []string
		want      string
	}{
		{"an unknown or revoked key", unknown, nil, "check the server key in TERMA_API_KEY"},
		{"a Mirador key", mirador, nil, "not to a project server key"},
		{"a CLI token", "ter_cli_" + orgA().ID, nil, "not to a project server key"},
		{"a key for no project", projectless, nil, "belongs to no project"},
		{"a key that cannot ingest", noIngest, nil, "with the Ingest permission"},
		{"a key with no permissions", bare, nil, "with the Ingest permission"},
		{"another organization's id", testServerKey, []string{"--org", orgB().ID}, "unset it to sign in to " + orgB().ID + " as a person"},
		{"an organization by name", testServerKey, []string{"--org", "acme"}, "--org acme: under a server key, setup cannot look up an organization by name — pass its id, or leave --org out"},
		{"another project's id", testServerKey, []string{"--project", other}, "--project " + other + ": the server key in TERMA_API_KEY is project " + project + "'s"},
		{"a project by name", testServerKey, []string{"--project", "Acme API"}, "--project Acme API: under a server key, setup cannot look up a project by name — pass its id, or leave --project out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway, _ := keySandbox(t)
			maps.Copy(gateway.serverKeys, map[string]string{mirador: project, projectless: "", noIngest: project, bare: project})
			gateway.keyPermissions = map[string]map[string]bool{noIngest: {"read": true, "write": true, "ingest": false}, bare: nil}
			t.Setenv("TERMA_API_KEY", tc.key)
			out, err := runTerma(t, append([]string{"setup", "--yes", "--harness", "claude"}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("setup = %v, want %q\n%s", err, tc.want, out)
			}
			if file, err := config.LoadFile(testApp.dir); err != nil || file.Profiles[config.DefaultProfile] != nil {
				t.Fatalf("a refused setup recorded the profile: %v", err)
			}
			if key, _ := keystore.Get(testApp.dir, project); key != "" {
				t.Fatal("a refused setup stored the key")
			}
			if !strings.HasPrefix(tc.key, "ter_srv_") && gateway.whoamis.Load() != 0 {
				t.Fatal("a credential that is no project server key was sent to the auth host")
			}
		})
	}
}

func TestSetupWithAReadServerKeyCautions(t *testing.T) {
	gateway, project := keySandbox(t)
	gateway.keyPermissions = map[string]map[string]bool{testServerKey: {"read": true, "write": false, "ingest": true}}
	out, err := runTerma(t, "setup", "--yes", "--harness", "claude", "--org", orgA().ID, "--project", project)
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if !strings.Contains(flat(out), "it can also read the project's data, and anything on this machine can use it: an Ingest-only key is enough") {
		t.Errorf("setup did not caution about the key:\n%s", out)
	}
	if key, err := keystore.Get(testApp.dir, project); err != nil || key != testServerKey {
		t.Fatalf("project key = %q, %v", key, err)
	}
}

func TestSetupWithAServerKeyReplacesTheAgentsKeys(t *testing.T) {
	_, project := keySandbox(t)
	if err := keystore.SetFor(testApp.dir, "claude", project, rotatedKey, keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}
	setupWithKey(t)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	pol, err := testApp.relayDeps().Resolver(cfg)(claim.Claim{ProjectID: project, Tool: "claude-code", Account: sendas.NoPersonLane})
	if err != nil || pol.Key != testServerKey {
		t.Fatalf("the relay sends Claude Code's session with %q, %v; want the server key", pol.Key, err)
	}
}

func TestAFailedServerKeySetupChangesNothing(t *testing.T) {
	gateway, project := keySandbox(t)
	if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		p.SelectOrganization(orgA().ID, orgA().Name)
		p.PinEnvironment(config.EnvDev)
		p.Project, p.Harnesses = projectsIn(orgA().ID)[0].ID, []string{"codex"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := keystore.SetFor(testApp.dir, "claude", project, rotatedKey, keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}
	before := machineFiles(t)
	gateway.policyBody = "unavailable"
	if out, err := runTerma(t, "setup", "--yes", "--harness", "claude", "--insecure-storage"); err == nil || gateway.keyPolicies.Load() != 1 {
		t.Fatalf("setup with the policy fetch failing: %v\n%s", err, out)
	}
	if after := machineFiles(t); after != before {
		t.Fatalf("a failed setup changed the machine's sign-in:\n%s\nwas\n%s", after, before)
	}
	if file, err := config.LoadFile(testApp.dir); err != nil || !slices.Equal(file.Profiles[config.DefaultProfile].Harnesses, []string{"claude", "codex"}) {
		t.Fatalf("recorded agents = %v, %v", file.Profiles[config.DefaultProfile].Harnesses, err)
	}
}

func TestAServerKeySetupFailingOnItsAgentsKeepsTheSecretStorage(t *testing.T) {
	keySandbox(t)
	if out, err := runTerma(t, "setup", "--yes", "--harness", "not-an-agent", "--insecure-storage"); err == nil {
		t.Fatalf("setup with an unknown agent: %v\n%s", err, out)
	}
	if config.InsecureStorage(testApp.dir) {
		t.Fatal("a failed setup recorded --insecure-storage")
	}
}

func machineFiles(t *testing.T) string {
	t.Helper()
	file, err := config.LoadFile(testApp.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range file.Profiles {
		p.Harnesses = nil
	}
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	all := string(data)
	for _, p := range []string{filepath.Join(testApp.dir, "keys.json"), config.CredentialsPath(testApp.dir)} {
		data, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		all += string(data)
	}
	return all
}

func TestServerKeySetupMovesTheKeyWhereSecretsAreKept(t *testing.T) {
	gateway, project := keySandbox(t)
	if out, err := runTerma(t, "setup", "--yes", "--harness", "claude", "--insecure-storage"); err != nil {
		t.Fatalf("setup --insecure-storage: %v\n%s", err, out)
	}
	login := storedSession(gateway)
	if err := saveSignIn(testApp.dir, login); err != nil {
		t.Fatal(err)
	}
	keysFile, credentialsFile := filepath.Join(testApp.dir, "keys.json"), config.CredentialsPath(testApp.dir)
	inPlainText := func(file, secret string) bool {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(data), secret)
	}
	if !inPlainText(keysFile, testServerKey) || !inPlainText(credentialsFile, login.AccessToken) || !inPlainText(credentialsFile, login.RefreshToken) {
		t.Fatal("--insecure-storage kept the key or the login elsewhere")
	}
	t.Setenv("TERMA_API_KEY", rotatedKey)
	setupWithKey(t)
	if inPlainText(keysFile, testServerKey) || inPlainText(keysFile, rotatedKey) || inPlainText(credentialsFile, login.AccessToken) || inPlainText(credentialsFile, login.RefreshToken) {
		t.Fatal("a secret stayed in plain text after setup chose the keychain")
	}
	if key, err := keystore.Get(testApp.dir, project); err != nil || key != rotatedKey {
		t.Fatalf("project key = %q, %v; want the rotated one", key, err)
	}
	if cred, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != nil || cred.AccessToken != login.AccessToken || cred.RefreshToken != login.RefreshToken {
		t.Fatalf("the login behind the key: %v", err)
	}
}

func TestServerKeySetupWithNoKeychainSaysTheKeyIsInPlainText(t *testing.T) {
	_, project := keySandbox(t)
	secret.FailForTest(t, testApp.dir)
	out, err := runTerma(t, "setup", "--yes", "--harness", "claude")
	if err != nil || !strings.Contains(out, "no system keychain could be used") {
		t.Fatalf("setup with no keychain: %v\n%s", err, out)
	}
	if !keystore.StoredInFile(testApp.dir, project) || !config.InsecureStorage(testApp.dir) {
		t.Fatal("the key is not recorded as kept in keys.json")
	}
	if key, err := keystore.Get(testApp.dir, project); err != nil || key != testServerKey {
		t.Fatalf("project key = %q, %v", key, err)
	}
}

func TestServerKeySetupRecordsALoginTheKeychainRefuses(t *testing.T) {
	gateway, project := keySandbox(t)
	if out, err := runTerma(t, "setup", "--yes", "--harness", "claude", "--insecure-storage"); err != nil {
		t.Fatalf("setup --insecure-storage: %v\n%s", err, out)
	}
	if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
	secret.RefuseForTest(t, testApp.dir, "user-credential/")
	t.Setenv("TERMA_API_KEY", rotatedKey)
	setupWithKey(t)
	if keystore.StoredInFile(testApp.dir, project) {
		t.Fatal("the keychain took the key, so it should have moved there")
	}
	if !auth.StoredInFile(testApp.dir, config.DefaultProfile) || !config.InsecureStorage(testApp.dir) {
		t.Fatal("a login left in plain text is not recorded")
	}
}

func TestServerKeyRotationWaitsForALockedKeychain(t *testing.T) {
	_, project := keySandbox(t)
	setupWithKey(t)
	before := machineFiles(t)
	unlock := secret.FailForTest(t, testApp.dir)
	t.Setenv("TERMA_API_KEY", rotatedKey)
	if out, err := runTerma(t, "setup", "--yes", "--harness", "claude"); err == nil || !strings.Contains(out+err.Error(), "unlock the system keychain") {
		t.Fatalf("rotation with the keychain locked: %v\n%s", err, out)
	}
	if after := machineFiles(t); after != before {
		t.Fatalf("a refused rotation changed the machine:\n%s\nwas\n%s", after, before)
	}
	unlock()
	setupWithKey(t)
	if key, err := keystore.Get(testApp.dir, project); err != nil || key != rotatedKey {
		t.Fatalf("project key = %q, %v; want the rotated one", key, err)
	}
}

func TestSetupWithARotatedServerKeyReplacesTheOld(t *testing.T) {
	_, project := keySandbox(t)
	setupWithKey(t)
	t.Setenv("TERMA_API_KEY", rotatedKey)
	setupWithKey(t)
	if key, err := keystore.Get(testApp.dir, project); err != nil || key != rotatedKey {
		t.Fatalf("project key = %q, %v; want the rotated one", key, err)
	}
}

func TestServerKeySetupAndSignInTakeTurns(t *testing.T) {
	gateway, project := keySandbox(t)
	if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
	setupWithKey(t)
	if cred, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != nil || cred.UserID != "u-1" {
		t.Fatalf("the login was not kept: %+v, %v", cred, err)
	}
	t.Setenv("TERMA_API_KEY", "")
	logins, keyed := gateway.policies.Load(), gateway.keyPolicies.Load()
	refreshAsTheRelay(t, project)
	if gateway.policies.Load() != logins || gateway.keyPolicies.Load() != keyed+1 {
		t.Fatal("a profile set up with a server key refreshed its policy with the login")
	}

	personal := projectsIn(orgA().ID)[0].ID
	if out, err := runTerma(t, "setup", "--yes", "--harness", "claude", "--org", orgA().ID, "--project", personal); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if cfg, err := testApp.loadConfig(); err != nil || cfg.ServerKeySignIn || cfg.Project != personal {
		t.Fatalf("after signing in as a person: %+v, %v", cfg, err)
	}
	logins, keyed = gateway.policies.Load(), gateway.keyPolicies.Load()
	refreshAsTheRelay(t, personal)
	if gateway.policies.Load() != logins+1 || gateway.keyPolicies.Load() != keyed {
		t.Fatal("a signed-in profile refreshed its policy with the server key")
	}
}

func TestServerKeyProfileOnAnotherAuthHost(t *testing.T) {
	keySandbox(t)
	setupWithKey(t)
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_AUTH_URL", "https://auth.elsewhere.example")
	doctorOut, _ := runTerma(t, "doctor")
	if !strings.Contains(doctorOut, "set up against a different auth host") || !strings.Contains(doctorOut, "TERMA_API_KEY=") {
		t.Errorf("doctor on another auth host:\n%s", doctorOut)
	}
	if statusOut, _ := runTerma(t, "status"); !strings.Contains(statusOut, "server key set up against a different auth host") {
		t.Errorf("status on another auth host:\n%s", statusOut)
	}
}

func TestServerKeySetupEnrollsItsOwnProjectNotAPersonalOne(t *testing.T) {
	_, project := keySandbox(t)
	if out, err := runTerma(t, "setup", "--yes", "--harness", "claude", "--insecure-storage"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	st := loadState(t)
	if len(st.Projects) != 1 || st.Projects[0].ProjectID != project || st.Projects[0].Personal {
		t.Fatalf("enrolled projects = %+v, want only the key's project, not personal", st.Projects)
	}
}
