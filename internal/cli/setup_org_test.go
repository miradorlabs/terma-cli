package cli

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestSetupEnrollsOnlyThePersonalWorkspacesProjects(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.policyBodies = map[string]string{
		projectsIn(orgA().ID)[0].ID: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/web"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectsIn(orgB().ID)[0].ID: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/beta/core"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("TERMA_POLICY_STUB", "")
	signInTo(t, gateway, orgB())

	out, err := runTerma(t, "setup", "--harness", "codex")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Acme Web") || strings.Contains(out, "Beta") || strings.Contains(out, "Organizations") {
		t.Errorf("setup output names another organization or misses the personal workspace's project:\n%s", out)
	}
	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load = %v, found=%v", err, found)
	}
	for _, tm := range st.Teams {
		if tm.OrganizationID != orgA().ID {
			t.Fatalf("enrolled %+v outside the personal workspace", tm)
		}
	}
	if org, _, _ := selected(t); org != orgA().ID {
		t.Fatalf("the personal workspace should be recorded on the profile, not %s", org)
	}
	if out, err := runTerma(t, "setup", "--org", "beta", "--harness", "codex"); err == nil || !strings.Contains(err.Error(), "unknown flag: --org") {
		t.Fatalf("setup --org = %v, want the flag gone\n%s", err, out)
	}
}

func signInTo(t *testing.T, f *fakeAuth, org organization) {
	t.Helper()
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.OrganizationID, p.OrganizationName = org.ID, org.Name }); err != nil {
		t.Fatal(err)
	}
}

func TestSetupStoppedAtTheOrganizationStepKeepsTheCredentialWhereItWas(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.orgsDown = true
	authSandbox(t, gateway)
	sandboxMachine(t)
	if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
	if auth.StoredInFile(testApp.dir, config.DefaultProfile) {
		t.Skip("no keychain to keep the credential in")
	}
	out, err := runTerma(t, "setup", "--harness", "codex", "--insecure-storage")
	if err == nil || !strings.Contains(err.Error(), "find your personal workspace") {
		t.Fatalf("setup should stop at the organization step: %v\n%s", err, out)
	}
	if config.InsecureStorage(testApp.dir) || auth.StoredInFile(testApp.dir, config.DefaultProfile) {
		t.Fatal("the credential stayed in plain text after setup stopped")
	}
}
