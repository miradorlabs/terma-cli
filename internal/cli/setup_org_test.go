package cli

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestSetupEnrollsThePersonalWorkspacesDefaultProject(t *testing.T) {
	gateway := newFakeAuth(t)
	acmeWeb := projectsIn(orgA().ID)[0].ID
	gateway.policyBodies = map[string]string{acmeWeb: policyBody("github.com/acme/web")}
	setupMachine(t, gateway)

	out, err := runTerma(t, "setup", "--harness", "codex")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	st := loadState(t)
	if len(st.Projects) != 1 || st.Projects[0].ProjectID != acmeWeb || st.Projects[0].OrganizationID != orgA().ID || !st.Projects[0].Personal {
		t.Fatalf("enrolled projects = %+v, want only the personal workspace's default project", st.Projects)
	}
	if org, project, _ := selected(t); org != orgA().ID || project != acmeWeb {
		t.Fatalf("profile = org %s project %s, want the personal workspace", org, project)
	}
}

func TestSetupRefusesAnIncompatibleStoredSignInAndWritesNothing(t *testing.T) {
	acme := projectsIn(orgA().ID)[0]
	notDefault := acme
	notDefault.IsDefault = false
	second := project{ID: "aaaaaaaa-0000-4000-8000-000000000002", Name: "Acme API", OrganizationID: orgA().ID}
	for _, tc := range []struct {
		name     string
		orgs     []organization
		projects []project
		want     string
	}{
		{"two organizations", []organization{orgA(), orgB()}, nil, "it belongs to 2 organizations"},
		{"a shared organization", []organization{orgB()}, nil, "no personal workspace yet"},
		{"two projects", nil, []project{acme, second}, "its personal workspace has 2 projects"},
		{"no default project", nil, []project{notDefault}, "has no default project yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := newFakeAuth(t)
			gateway.orgs = tc.orgs
			if tc.projects != nil {
				gateway.projects = map[string][]project{orgA().ID: tc.projects}
			}
			setupMachine(t, gateway)
			out, err := runTerma(t, "setup", "--harness", "codex", "--yes")
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Nothing was set up.") ||
				strings.Contains(err.Error(), olderLeftAsIs) {
				t.Fatalf("setup = %v, want %q\n%s", err, tc.want, out)
			}
			if _, found, err := routing.Load(testApp.stateDir, config.DefaultProfile); found || err != nil {
				t.Fatalf("routing state written for an incompatible account (found=%v, err=%v)", found, err)
			}
			if org, project, _ := selected(t); org != "" || project != "" {
				t.Fatalf("profile recorded org %q project %q for an incompatible account", org, project)
			}
			if gateway.policies.Load() != 0 {
				t.Fatalf("fetched %d policies for an incompatible account", gateway.policies.Load())
			}
			if cred, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != nil || cred.RefreshToken == "" || gateway.revokes.Load() != 0 || gateway.exchanges.Load() != 0 {
				t.Fatalf("stored sign-in after refusal: %v (err %v), %d revokes, %d logins; want it kept, unrevoked, and no new login", cred, err, gateway.revokes.Load(), gateway.exchanges.Load())
			}
		})
	}
}

func TestDesktopGrantForAnIncompatibleAccountKeepsNoSignIn(t *testing.T) {
	gateway := grantSandbox(t)
	gateway.orgs = []organization{orgA(), orgB()}
	gateway.grant("c1", deskUser)
	stdout, _, err := desktopSetup(t, identityLine(deskUser, personalOrg().ID)+`{"code":"c1"}`+"\n", personalOrg().ID, personalProject())
	if code := grantFailure(t, stdout, err); code != auth.GrantBadInput || !strings.Contains(stdout, "Terma CLI 0.3.x") {
		t.Fatalf("code = %s, want %s naming 0.3.x:\n%s", code, auth.GrantBadInput, stdout)
	}
	if org, _, n := selected(t); org != "" || n != 0 || gateway.revokes.Load() != 1 {
		t.Fatalf("org %q, %d sign-ins kept, %d revokes; want nothing kept and the minted session ended", org, n, gateway.revokes.Load())
	}
}

func signInTo(t *testing.T, f *fakeAuth, org organization) {
	t.Helper()
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.SelectOrganization(org.ID, org.Name) }); err != nil {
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
	if err == nil || !strings.Contains(err.Error(), "list your organizations") {
		t.Fatalf("setup should stop at the organization step: %v\n%s", err, out)
	}
	if config.InsecureStorage(testApp.dir) || auth.StoredInFile(testApp.dir, config.DefaultProfile) {
		t.Fatal("the credential stayed in plain text after setup stopped")
	}
}

func TestSetupOrgFlagMustNameThePersonalOrganization(t *testing.T) {
	for _, tc := range []struct {
		org     string
		unnamed bool
		want    string
	}{
		{orgB().ID, false, "--org " + orgB().ID + " is not your personal organization (Acme)"},
		{orgB().ID, true, "--org " + orgB().ID + " is not your personal organization (" + orgA().ID + ")"},
		{"Beta Labs", false, "--org Beta Labs is not your personal organization (Acme)"},
		{"acme", false, ""},
		{orgA().ID, false, ""},
	} {
		t.Run(tc.org, func(t *testing.T) {
			gateway := newFakeAuth(t)
			if tc.unnamed {
				unnamed := orgA()
				unnamed.Name = ""
				gateway.orgs = []organization{unnamed}
			}
			setupMachine(t, gateway)
			out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--org", tc.org)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("setup --org %s: %v\n%s", tc.org, err, out)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("setup --org %s = %v, want %q\n%s", tc.org, err, tc.want, out)
			}
			if _, found, _ := routing.Load(testApp.stateDir, config.DefaultProfile); found {
				t.Fatal("routing state written for another organization")
			}
		})
	}
}
