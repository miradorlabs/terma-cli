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

func TestSetupWithOtherOrganizationsOrProjectsWarnsAndEnrollsOnlyThePersonalDefault(t *testing.T) {
	acme := projectsIn(orgA().ID)[0]
	second := project{ID: "aaaaaaaa-0000-4000-8000-000000000002", Name: "Acme API", OrganizationID: orgA().ID}
	notice := "this version of Terma CLI sends session data to your user profile only."
	for _, tc := range []struct {
		name     string
		orgs     []organization
		projects []project
		want     string
	}{
		{"a shared organization listed first", []organization{orgB(), orgA()}, nil, notice},
		{"two projects, the default last", nil, []project{second, acme}, notice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := newFakeAuth(t)
			if tc.orgs != nil {
				gateway.orgs = tc.orgs
			}
			if tc.projects != nil {
				gateway.projects = map[string][]project{orgA().ID: tc.projects}
			}
			setupMachine(t, gateway)
			out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--no-browser")
			if err != nil {
				t.Fatalf("setup: %v\n%s", err, out)
			}
			flat := strings.Join(strings.Fields(out), " ")
			banner := strings.Index(flat, "! Warning: "+tc.want)
			if banner < 0 || !strings.Contains(flat, "Routing "+tc.want) {
				t.Fatalf("setup output does not warn %q in a banner and the summary:\n%s", tc.want, out)
			}
			if summary := strings.Index(flat, "Signed in"); summary < 0 || banner > summary {
				t.Fatalf("the warning banner must come before the summary, as the agents are chosen:\n%s", out)
			}
			st := loadState(t)
			if len(st.Projects) != 1 || st.Projects[0].ProjectID != acme.ID || st.Projects[0].OrganizationID != orgA().ID || !st.Projects[0].Personal {
				t.Fatalf("enrolled projects = %+v, want only the personal workspace's default project", st.Projects)
			}
			if org, project, _ := selected(t); org != orgA().ID || project != acme.ID {
				t.Fatalf("profile = org %s project %s, want the personal workspace", org, project)
			}
			if gateway.policies.Load() != 1 {
				t.Fatalf("fetched %d policies, want only the personal default project's", gateway.policies.Load())
			}
		})
	}
}

func TestSetupForASingleWorkspaceDoesNotWarn(t *testing.T) {
	gateway := newFakeAuth(t)
	setupMachine(t, gateway)
	out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--no-browser")
	if err != nil || strings.Contains(out, "Routing") {
		t.Fatalf("setup = %v, want no routing warning:\n%s", err, out)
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
		{"only a shared organization", []organization{orgB()}, nil, "no user profile yet: sign in to Terma on the web to create it"},
		{"two personal organizations", []organization{orgA(), asPersonal(orgB())}, nil, "more than one user profile"},
		{"no default project", nil, []project{notDefault}, "is not ready yet: sign in to Terma on the web"},
		{"many projects, none the default", []organization{orgA(), orgB()}, []project{notDefault, second}, "user profile is not ready yet"},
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
	gateway.orgs = []organization{orgB()}
	gateway.grant("c1", deskUser)
	stdout, _, err := desktopSetup(t, identityLine(deskUser, personalOrg().ID)+`{"code":"c1"}`+"\n", personalOrg().ID, personalProject())
	if code := grantFailure(t, stdout, err); code != auth.GrantBadInput || !strings.Contains(stdout, desktopRefusal+"your account has no user profile yet:") {
		t.Fatalf("code = %s, want %s naming the missing personal workspace:\n%s", code, auth.GrantBadInput, stdout)
	}
	if org, _, n := selected(t); org != "" || n != 0 || gateway.revokes.Load() != 1 {
		t.Fatalf("org %q, %d sign-ins kept, %d revokes; want nothing kept and the minted session ended", org, n, gateway.revokes.Load())
	}
}

func TestDesktopGrantForAnAccountInOtherOrganizationsSetsUpAndWarns(t *testing.T) {
	gateway := grantSandbox(t)
	gateway.orgs = []organization{orgB(), orgA()}
	gateway.grant("c1", deskUser)
	stdout, stderr, err := desktopSetup(t, identityLine(deskUser, personalOrg().ID)+`{"code":"c1"}`+"\n", personalOrg().ID, personalProject())
	if err != nil {
		t.Fatalf("setup: %v\n%s%s", err, stdout, stderr)
	}
	if flat := strings.Join(strings.Fields(stdout), " "); !strings.Contains(flat, "Routing this version of Terma CLI sends session data to your user profile only.") || strings.Contains(flat, "! Warning:") {
		t.Fatalf("a desktop grant carries the routing warning in its summary only, not as a banner:\n%s", stdout)
	}
	if org, project, n := selected(t); org != personalOrg().ID || project != personalProject() || n != 1 || gateway.revokes.Load() != 0 {
		t.Fatalf("org %q project %q, %d sign-ins, %d revokes; want the personal workspace kept", org, project, n, gateway.revokes.Load())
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
	if err == nil || !strings.Contains(err.Error(), "look up your account") {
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
		{orgB().ID, false, "--org " + orgB().ID + " is not the account you are signed in to"},
		{orgB().ID, true, "--org " + orgB().ID + " is not the account you are signed in to"},
		{"Beta Labs", false, "--org Beta Labs is not the account you are signed in to"},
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

func TestSetupRefusedAccessDoesNotMentionAnOrganization(t *testing.T) {
	for want, refuse := range map[string]func(*fakeAuth){
		"look up your user profile: you do not have access (":   func(f *fakeAuth) { f.orgGone = orgA().ID },
		"read your collection policy: you do not have access (": func(f *fakeAuth) { f.orgGonePolicyOnly = orgA().ID },
		"read your collection policy: Terma could not find it (": func(f *fakeAuth) {
			f.goneProjects = map[string]bool{personalProject(): true}
		},
	} {
		t.Run(want, func(t *testing.T) {
			gateway := newFakeAuth(t)
			refuse(gateway)
			setupMachine(t, gateway)
			out, err := runTerma(t, "setup", "--harness", "codex", "--yes")
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("setup = %v, want %q\n%s", err, want, out)
			}
			if found := accountModelPattern.FindString(out + err.Error()); found != "" {
				t.Fatalf("setup mentions %q: %v\n%s", found, err, out)
			}
		})
	}
}
