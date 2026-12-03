package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
)

const (
	projectsAcmeWeb         = "aaaaaaaa-0000-4000-8000-000000000001"
	acmeAPI                 = "aaaaaaaa-0000-4000-8000-000000000002"
	betaCore                = "bbbbbbbb-0000-4000-8000-000000000001"
	projectsPersonalOrg     = "99999999-9999-4999-8999-999999999999"
	projectsPersonalProject = "pppppppp-0000-4000-8000-000000000001"
)

func policyBody(repos ...string) string {
	list, _ := json.Marshal(repos)
	return `{"policy":{"version":"1.1","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"git_hooks":true,"per_repository":{"repositories":` +
		string(list) + `}}},"revision":3,"updated_at":"2026-11-01T00:00:00Z"}`
}

func wildcardPolicyBody(repos ...string) string {
	list, _ := json.Marshal(repos)
	return `{"policy":{"version":"2.0","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"git_hooks":true,"per_repository":{"repositories":` +
		string(list) + `}}},"revision":4,"updated_at":"2026-11-01T00:00:00Z"}`
}

const globalBody = `{"policy":{"version":"1.1","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"git_hooks":true,"global":{}}},"revision":2,"updated_at":"2026-11-01T00:00:00Z"}`

func orgPersonal() organization {
	return organization{ID: projectsPersonalOrg, Name: "Personal", Type: "personal"}
}

func routedMachine(t *testing.T, user string, seed func(*fakeAuth, *routing.State) error) (*fakeAuth, string) {
	t.Helper()
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	f.policyBodies = map[string]string{
		projectsAcmeWeb:         policyBody("github.com/acme/web"),
		acmeAPI:                 policyBody("github.com/acme/api"),
		betaCore:                policyBody("github.com/beta/core"),
		projectsPersonalProject: globalBody,
	}
	if user == "" {
		user = "u-1"
	}
	cred := storedSessionOf(f, user)
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	account := cred.Account()
	if _, err := routing.Create(testApp.stateDir, config.DefaultProfile, account, func(s *routing.State) error {
		if seed == nil {
			return nil
		}
		return seed(f, s)
	}); err != nil {
		t.Fatal(err)
	}
	return f, account
}

func stateProject(f *fakeAuth, org, project string, personal bool, repos ...string) routing.Project {
	pol := config.Policy{
		Mode: config.ModeRepo, Repositories: repos, Revision: 1, FetchedAt: time.Now().UTC(),
		OrganizationID: org, AuthURL: f.srv.URL, ProjectID: project, GitHooks: true,
	}
	if personal && len(repos) == 0 {
		pol.Mode = config.ModeGlobal
	}
	return routing.Project{OrganizationID: org, AuthURL: f.srv.URL, ProjectID: project, Personal: personal, Policy: pol}
}

func projectsJSON(t *testing.T, args ...string) (projectsView, string, error) {
	t.Helper()
	stdout, stderr, err := termaRun{}.exec(t, append([]string{"projects", "--json"}, args...)...)
	var v projectsView
	if err == nil {
		if jerr := json.Unmarshal([]byte(stdout), &v); jerr != nil {
			t.Fatalf("projects --json printed no JSON (%v):\n%s\n%s", jerr, stdout, stderr)
		}
	}
	return v, stdout + stderr, err
}

func loadState(t *testing.T) routing.State {
	t.Helper()
	st, ok, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !ok {
		t.Fatalf("routing state: ok=%v, err=%v", ok, err)
	}
	return st
}

func (v projectsView) row(org, project string) (orgRow, projectRow, bool) {
	for _, o := range v.Organizations {
		for _, t := range o.Projects {
			if o.ID == org && t.ID == project {
				return o, t, true
			}
		}
	}
	return orgRow{}, projectRow{}, false
}

func TestProjectsHasNoAuthorizeOrOrgReauthFlags(t *testing.T) {
	cmd := commandNamed(testApp.NewRootCommand(), "projects")
	if cmd == nil {
		t.Fatal("projects command not registered")
	}
	for _, forbidden := range []string{"authorize", "org", "no-browser"} {
		if fl := cmd.Flags().Lookup(forbidden); fl != nil {
			t.Errorf("terma projects exposes removed flag --%s", forbidden)
		}
	}
}

func TestProjectsHonorsPersistentOutputFlag(t *testing.T) {
	routedMachine(t, "alice", nil)
	prevAsk, prevForm := testApp.canAsk, testApp.runForm
	t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
	testApp.canAsk = func() bool { return true }
	testApp.runForm = func(*prompt.Form) ([]prompt.Item, error) {
		t.Fatal("interactive checklist must not open under --output json")
		return nil, nil
	}

	stdout, stderr, err := termaRun{}.exec(t, "projects", "--output", "json")
	if err != nil {
		t.Fatalf("projects --output json: %v\n%s\n%s", err, stdout, stderr)
	}
	var v projectsView
	if err := json.Unmarshal([]byte(stdout), &v); err != nil {
		t.Fatalf("projects --output json emitted non-JSON (%v):\n%s", err, stdout)
	}
	if _, _, ok := v.row(orgA().ID, acmeAPI); !ok {
		t.Fatalf("projects --output json missing Acme API: %+v", v.Organizations)
	}
	for _, bad := range []string{"yaml", "csv", "bogus"} {
		_, _, err := termaRun{}.exec(t, "projects", "--output", bad)
		if err == nil {
			t.Errorf("projects --output %s succeeded, want error", bad)
		}
	}
}

func TestProjectsListsAllOrgsOnSingleUserTokenAndHidesProjectNotFound(t *testing.T) {
	f, _ := routedMachine(t, "alice", nil)
	f.orgs = []organization{orgPersonal(), orgA(), orgB()}
	f.projects = map[string][]project{
		projectsPersonalOrg: {{ID: projectsPersonalProject, Name: "Personal", OrganizationID: projectsPersonalOrg}},
		orgA().ID:           projectsIn(orgA().ID),
		orgB().ID:           projectsIn(orgB().ID),
	}
	f.goneProjects = map[string]bool{projectsAcmeWeb: true}
	f.forbiddenProjects = map[string]bool{acmeAPI: true}

	v, out, err := projectsJSON(t)
	if err != nil {
		t.Fatalf("projects: %v\n%s", err, out)
	}
	if len(v.Organizations) != 3 || v.Organizations[2].ID != projectsPersonalOrg {
		t.Fatalf("organizations = %+v, want Personal last", v.Organizations)
	}
	if _, _, ok := v.row(orgA().ID, projectsAcmeWeb); ok {
		t.Error("project returning 403 PROJECT_NOT_FOUND should be hidden")
	}
	if _, api, ok := v.row(orgA().ID, acmeAPI); !ok || api.Unreadable == "" {
		t.Errorf("project returning bare 403 = %+v (listed=%v), want unreadable", api, ok)
	}
	if _, beta, ok := v.row(orgB().ID, betaCore); !ok || beta.Collects != "github.com/beta/core" {
		t.Errorf("Beta Core = %+v (listed=%v)", beta, ok)
	}
	if _, pers, ok := v.row(projectsPersonalOrg, projectsPersonalProject); !ok || pers.Collects != personalCollects {
		t.Errorf("Personal = %+v (listed=%v)", pers, ok)
	}

	f.forbiddenProjects = nil
	text, err := runTerma(t, "projects")
	if err != nil {
		t.Fatalf("projects text: %v\n%s", err, text)
	}
	if !strings.Contains(flat(text), "! Sending to Nowhere. Nothing is sent.") || strings.Contains(text, "[ ]") || strings.Contains(text, personalCollects) {
		t.Errorf("text output is not the short summary:\n%s", text)
	}
	if strings.Contains(text, "--authorize") || strings.Contains(text, "--org") {
		t.Errorf("text output mentions removed flags:\n%s", text)
	}
}

func TestProjectsListsConcurrentlyBoundedAndInOrder(t *testing.T) {
	const nOrgs, nProjects = 6, 3
	orgs := make([]organization, 0, nOrgs)
	projects := map[string][]project{}
	for i := range nOrgs {
		o := organization{ID: fmt.Sprintf("cccccccc-0000-4000-8000-%012d", i), Name: fmt.Sprintf("Org %d", i), Role: "member"}
		orgs = append(orgs, o)
		for j := range nProjects {
			projects[o.ID] = append(projects[o.ID], project{
				ID: fmt.Sprintf("dddddddd-%04d-4000-8000-%012d", i, j), Name: fmt.Sprintf("Project %d.%d", i, j), OrganizationID: o.ID,
			})
		}
	}
	f, _ := routedMachine(t, "alice", nil)
	f.orgs, f.projects = orgs, projects
	for i, o := range orgs {
		for j, p := range projects[o.ID] {
			f.policyBodies[p.ID] = policyBody(fmt.Sprintf("github.com/o%d/t%d", i, j))
		}
	}
	var inFlight, peak atomic.Int32
	f.slow = func(r *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for m := peak.Load(); n > m && !peak.CompareAndSwap(m, n); m = peak.Load() {
		}
		delay := time.Millisecond
		if project := r.URL.Query().Get("project_id"); project != "" {
			var i, j int
			_, _ = fmt.Sscanf(project, "dddddddd-%04d-4000-8000-%012d", &i, &j)
			delay = time.Duration(nProjects-j) * 3 * time.Millisecond
		} else if org := r.URL.Query().Get("organization_id"); org != "" {
			var i int
			_, _ = fmt.Sscanf(org, "cccccccc-0000-4000-8000-%012d", &i)
			delay = time.Duration(nOrgs-i) * 3 * time.Millisecond
		}
		time.Sleep(delay)
	}

	v, out, err := projectsJSON(t)
	if err != nil {
		t.Fatalf("projects: %v\n%s", err, out)
	}
	if peak.Load() < 2 || peak.Load() > listLimit {
		t.Errorf("peak concurrent requests = %d, want between 2 and %d", peak.Load(), listLimit)
	}
	if len(v.Organizations) != nOrgs {
		t.Fatalf("got %d organizations, want %d", len(v.Organizations), nOrgs)
	}
	for i, o := range v.Organizations {
		if o.ID != orgs[i].ID || len(o.Projects) != nProjects {
			t.Fatalf("org[%d] = %+v, want %s with %d projects", i, o, orgs[i].ID, nProjects)
		}
		for j, tm := range o.Projects {
			want := projects[o.ID][j]
			if tm.ID != want.ID || tm.Collects != fmt.Sprintf("github.com/o%d/t%d", i, j) {
				t.Errorf("org[%d].project[%d] = %+v, want %s", i, j, tm, want.ID)
			}
		}
	}
}

func TestProjectsAnnotatesOrgNotAccessibleWithoutFailingOthers(t *testing.T) {
	for _, tc := range []struct {
		name           string
		projectsDenied bool
	}{
		{name: "projects endpoint returns ORG_NOT_ACCESSIBLE", projectsDenied: true},
		{name: "policy endpoint returns ORG_NOT_ACCESSIBLE", projectsDenied: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := routedMachine(t, "alice", nil)
			f.orgs = []organization{orgA(), orgB(), orgPersonal()}
			f.projects = map[string][]project{
				orgA().ID:           projectsIn(orgA().ID),
				orgB().ID:           projectsIn(orgB().ID),
				projectsPersonalOrg: {{ID: projectsPersonalProject, Name: "Personal", OrganizationID: projectsPersonalOrg}},
			}
			if tc.projectsDenied {
				f.orgGone = orgB().ID
			} else {
				f.orgGonePolicyOnly = orgB().ID
			}

			v, out, err := projectsJSON(t)
			if err != nil {
				t.Fatalf("projects: %v\n%s", err, out)
			}
			if v.Unlisted != "" {
				t.Fatalf("unexpected top-level Unlisted error: %q", v.Unlisted)
			}
			if _, api, ok := v.row(orgA().ID, acmeAPI); !ok || api.Collects != "github.com/acme/api" {
				t.Errorf("Acme API = %+v (ok=%v)", api, ok)
			}
			if _, pers, ok := v.row(projectsPersonalOrg, projectsPersonalProject); !ok || pers.Collects != personalCollects {
				t.Errorf("Personal = %+v (ok=%v)", pers, ok)
			}
			bi := slices.IndexFunc(v.Organizations, func(o orgRow) bool { return o.ID == orgB().ID })
			if bi < 0 || !v.Organizations[bi].Inaccessible || !strings.Contains(v.Organizations[bi].Note, "no longer have access") {
				t.Fatalf("Beta Labs row = %+v, want Inaccessible with clear note", v.Organizations[bi])
			}
			text, err := runTerma(t, "projects")
			if err != nil {
				t.Fatalf("projects text: %v\n%s", err, text)
			}
			if !strings.Contains(text, "Sending to") || strings.Contains(text, "Beta Labs") {
				t.Errorf("unexpected text output:\n%s", text)
			}
			if _, _, err := projectsJSON(t, "--select", betaCore); err == nil {
				t.Error("selecting a project in an ORG_NOT_ACCESSIBLE org should fail")
			}
		})
	}
}

func TestProjectsPreservesFreshGlobalPolicyOverStaleState(t *testing.T) {
	f, _ := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
		_, err := s.Select(stateProject(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
		return err
	})
	f.policyBodies[acmeAPI] = `{"policy":{"version":"1.1","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"git_hooks":false,"global":{}}},"revision":4,"updated_at":"2026-11-02T00:00:00Z"}`

	v, out, err := projectsJSON(t)
	if err != nil {
		t.Fatalf("projects: %v\n%s", err, out)
	}
	_, row, ok := v.row(orgA().ID, acmeAPI)
	if !ok {
		t.Fatal("Acme API row missing")
	}
	if len(row.Entries) != 0 || row.GitHooks || row.Collects != "nothing until an admin chooses repositories" {
		t.Fatalf("fresh global policy overwritten by stale state: %+v", row)
	}
}

func TestProjectsSelectRefreshesViewWhenPolicyChangesBetweenListAndTick(t *testing.T) {
	f, _ := routedMachine(t, "alice", nil)
	prevAsk, prevForm := testApp.canAsk, testApp.runForm
	t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
	testApp.canAsk = func() bool { return true }
	testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
		f.policyBodies[acmeAPI] = policyBody("github.com/acme/payments")
		items := slices.Clone(form.Items)
		for i := range items {
			if items[i].Label == "Acme API" {
				items[i].Selected = true
			}
		}
		return items, nil
	}

	stdout, stderr, err := termaRun{}.exec(t, "projects")
	if err != nil {
		t.Fatalf("projects --yes: %v\n%s\n%s", err, stdout, stderr)
	}
	st := loadState(t)
	if len(st.Projects) != 1 || !slices.Equal(st.Projects[0].Policy.Repositories, []string{"github.com/acme/payments"}) {
		t.Fatalf("ticked a stale policy: %+v\n%s", st.Projects, stdout)
	}
}

func TestProjectsCASRejectsStaleConsentAndAccountSwitch(t *testing.T) {
	t.Run("stale consent generation rejects Alice's open session", func(t *testing.T) {
		f, aliceAccount := routedMachine(t, "alice", nil)
		prevAsk, prevForm := testApp.canAsk, testApp.runForm
		t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
		testApp.canAsk = func() bool { return true }
		testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
			cur := loadState(t)
			if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, cur.ExpectConsent(), func(s *routing.State) error {
				_, err := s.Select(stateProject(f, orgB().ID, betaCore, false, "github.com/beta/core"))
				return err
			}); err != nil {
				t.Fatalf("concurrent tick: %v", err)
			}
			items := slices.Clone(form.Items)
			for i := range items {
				if items[i].Label == "Acme API" {
					items[i].Selected = true
				}
			}
			return items, nil
		}

		_, _, err := termaRun{}.exec(t, "projects")
		if !errors.Is(err, routing.ErrStaleGeneration) {
			t.Fatalf("got err = %v, want routing.ErrStaleGeneration", err)
		}
		st := loadState(t)
		if st.Account != aliceAccount || len(st.Projects) != 1 || st.Projects[0].ProjectID != betaCore {
			t.Fatalf("stale consent was replayed into state: %+v", st)
		}
	})

	t.Run("cross-account switch to Bob rejects Alice's open session", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			_, err := s.Select(stateProject(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
			return err
		})
		bobCred := storedSessionOf(f, "bob")
		bobAccount := bobCred.Account()

		prevAsk, prevForm := testApp.canAsk, testApp.runForm
		t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
		testApp.canAsk = func() bool { return true }
		testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
			if _, err := routing.Replace(testApp.stateDir, config.DefaultProfile, nil, bobAccount, func(s *routing.State) error {
				_, err := s.Select(stateProject(f, orgB().ID, betaCore, false, "github.com/beta/core"))
				return err
			}); err != nil {
				t.Fatalf("bob replace: %v", err)
			}
			items := slices.Clone(form.Items)
			for i := range items {
				if items[i].Label == "Acme API" {
					items[i].Selected = false
				}
			}
			return items, nil
		}

		_, _, err := termaRun{}.exec(t, "projects")
		if !errors.Is(err, routing.ErrAccountMismatch) {
			t.Fatalf("got err = %v, want routing.ErrAccountMismatch", err)
		}
		st := loadState(t)
		if st.Account != bobAccount || len(st.Projects) != 1 || st.Projects[0].ProjectID != betaCore {
			t.Fatalf("Bob's routing state was modified by Alice's stale session: %+v", st)
		}
	})

	t.Run("background policy refresh does not break Alice's open session", func(t *testing.T) {
		var enrID string
		f, aliceAccount := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			var err error
			enrID, err = s.Select(stateProject(f, orgA().ID, projectsAcmeWeb, false, "github.com/acme/web"))
			return err
		})

		prevAsk, prevForm := testApp.canAsk, testApp.runForm
		t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
		testApp.canAsk = func() bool { return true }
		testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
			pol := config.Policy{
				Mode: config.ModeRepo, Repositories: []string{"github.com/acme/web", "github.com/acme/web2"},
				Revision: 5, FetchedAt: time.Now().UTC(), OrganizationID: orgA().ID, AuthURL: f.srv.URL, ProjectID: projectsAcmeWeb,
			}
			if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, routing.Expect{Account: aliceAccount}, func(s *routing.State) error {
				_, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: enrID, Epoch: 0, Policy: &pol})
				return err
			}); err != nil {
				t.Fatalf("background refresh: %v", err)
			}
			items := slices.Clone(form.Items)
			for i := range items {
				if items[i].Label == "Acme API" {
					items[i].Selected = true
				}
			}
			return items, nil
		}

		stdout, stderr, err := termaRun{}.exec(t, "projects")
		if err != nil {
			t.Fatalf("projects across background refresh failed: %v\n%s\n%s", err, stdout, stderr)
		}
		st := loadState(t)
		if len(st.Projects) != 2 {
			t.Fatalf("projects = %+v, want 2", st.Projects)
		}
		tm, ok := st.Project(enrID)
		if !ok || tm.Policy.Revision != 5 || len(tm.Policy.Repositories) != 2 {
			t.Fatalf("background refreshed policy lost: %+v", tm)
		}
	})

	t.Run("startup refuses when live sign-in belongs to another account", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", nil)
		if err := saveSignIn(testApp.dir, storedSessionOf(f, "bob")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := projectsJSON(t, "--select", acmeAPI); !errors.Is(err, routing.ErrAccountMismatch) {
			t.Fatalf("got err = %v, want routing.ErrAccountMismatch", err)
		}
		if st := loadState(t); len(st.Projects) != 0 {
			t.Fatalf("project ticked despite account mismatch: %+v", st.Projects)
		}
	})
}

func TestProjectsRefusesServerKeyProfiles(t *testing.T) {
	t.Run("TERMA_API_KEY env", func(t *testing.T) {
		routedMachine(t, "alice", nil)
		t.Setenv("TERMA_API_KEY", testServerKey)
		if _, _, err := projectsJSON(t); err == nil || !strings.Contains(err.Error(), "server key") {
			t.Fatalf("err = %v, want server key refusal", err)
		}
	})

	t.Run("ServerKeySignIn profile flag", func(t *testing.T) {
		routedMachine(t, "alice", nil)
		if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
			p.ServerKeySignIn = true
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := projectsJSON(t); err == nil || !strings.Contains(err.Error(), "server key") {
			t.Fatalf("err = %v, want server key refusal", err)
		}
	})

	t.Run("no_person routing state", func(t *testing.T) {
		f := newFakeAuth(t)
		authSandbox(t, f)
		sandboxMachine(t)
		t.Setenv("TERMA_POLICY_STUB", "")
		if _, err := routing.Create(testApp.stateDir, config.DefaultProfile, sendas.NoPersonLane, func(s *routing.State) error {
			_, err := s.Select(stateProject(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := projectsJSON(t); err == nil || !strings.Contains(err.Error(), "server key") {
			t.Fatalf("err = %v, want server key refusal", err)
		}
	})
}

func TestProjectsSelectWildcardOverlapGlobalAndNoKeyMinting(t *testing.T) {
	t.Run("select wildcard mints no key", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", nil)
		f.policyBodies[acmeAPI] = wildcardPolicyBody("github.com/acme/*")
		_, out, err := projectsJSON(t, "--select", "Acme API")
		if err != nil {
			t.Fatalf("projects --select: %v\n%s", err, out)
		}
		st := loadState(t)
		if len(st.Projects) != 1 || !st.Projects[0].Policy.Wildcards || !slices.Equal(st.Projects[0].Policy.Repositories, []string{"github.com/acme/*"}) {
			t.Fatalf("ticked wildcard project = %+v", st.Projects)
		}
		if key, err := keystore.Get(testApp.dir, acmeAPI); err != nil || key != "" {
			t.Errorf("keystore has minted key %q (err=%v), want none", key, err)
		}
		if pol, ok, err := config.ReadPolicy(testApp.stateDir, acmeAPI); err != nil || !ok || !pol.Wildcards {
			t.Errorf("stored policy file = (%+v, %v, %v)", pol, ok, err)
		}
	})

	t.Run("an overlap with a newer policy is reported", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			tm := stateProject(f, orgB().ID, betaCore, false, "github.com/acme/api")
			tm.Policy.UpdatedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			_, err := s.Select(tm)
			return err
		})
		f.policyBodies[acmeAPI] = wildcardPolicyBody("github.com/acme/*")
		v, out, err := projectsJSON(t, "--select", "Acme API")
		if err != nil {
			t.Fatalf("projects --select: %v\n%s", err, out)
		}
		if len(v.Overlaps) != 1 || v.Overlaps[0].Entry != "github.com/acme/api" || !strings.Contains(v.Overlaps[0].Project, "Beta") {
			t.Fatalf("overlaps = %+v, want github.com/acme/api to Beta Core", v.Overlaps)
		}
		if len(v.Order) != 2 || !strings.Contains(v.Order[0], "Beta") || !strings.Contains(v.Order[1], "Acme API") {
			t.Fatalf("order = %v, want Beta Core then Acme API", v.Order)
		}
		text, err := runTerma(t, "projects")
		if err != nil || !strings.Contains(flat(text), "! Conflict 'Beta Core' and 'Acme API' list the same repository.") || !strings.Contains(text, conflictStep) || strings.Contains(text, "Routing order") {
			t.Fatalf("projects text lacks the one conflict line (%v):\n%s", err, text)
		}
	})

	t.Run("shared org global policy is downgraded to empty repo mode", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", nil)
		f.policyBodies[acmeAPI] = globalBody
		v, out, err := projectsJSON(t, "--select", "Acme API")
		if err != nil {
			t.Fatalf("projects --select: %v\n%s", err, out)
		}
		if st := loadState(t); len(st.Projects) != 1 || st.Projects[0].Policy.Global() || len(st.Projects[0].Policy.Repositories) != 0 {
			t.Fatalf("state = %+v", st.Projects)
		}
		if !slices.ContainsFunc(v.Warnings, func(w string) bool { return strings.Contains(w, "collects nothing until an admin chooses") }) {
			t.Errorf("warnings = %v", v.Warnings)
		}
	})
}

func TestProjectsDeselectAndReleaseRequiresBlockedState(t *testing.T) {
	t.Run("deselect leaves personal", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			if _, err := s.Select(stateProject(f, orgA().ID, acmeAPI, false, "github.com/acme/*")); err != nil {
				return err
			}
			_, err := s.Select(stateProject(f, projectsPersonalOrg, projectsPersonalProject, true))
			return err
		})
		f.orgs = []organization{orgA(), orgPersonal()}
		f.projects = map[string][]project{
			orgA().ID:           projectsIn(orgA().ID),
			projectsPersonalOrg: {{ID: projectsPersonalProject, Name: "Personal", OrganizationID: projectsPersonalOrg}},
		}

		_, out, err := projectsJSON(t, "--deselect", acmeAPI)
		if err != nil {
			t.Fatalf("projects --deselect: %v\n%s", err, out)
		}
		if st := loadState(t); len(st.Projects) != 1 || !st.Projects[0].Personal {
			t.Fatalf("state after deselect = %+v", st)
		}
	})

	t.Run("release removes only suspended or refused projects", func(t *testing.T) {
		var active, refused string
		routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			var err error
			if active, err = s.Select(stateProject(f, orgA().ID, acmeAPI, false, "github.com/acme/api")); err != nil {
				return err
			}
			if refused, err = s.Select(stateProject(f, orgA().ID, projectsAcmeWeb, false, "github.com/acme/web")); err != nil {
				return err
			}
			for _, epoch := range []int64{0, 1} {
				if _, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: refused, Epoch: epoch, Failure: routing.Terminal}); err != nil {
					return err
				}
			}
			return nil
		})
		if _, _, err := projectsJSON(t, "--release", active); err == nil || !strings.Contains(err.Error(), "not suspended or refused") {
			t.Fatalf("releasing an active project = %v", err)
		}
		if _, out, err := projectsJSON(t, "--release", refused); err != nil {
			t.Fatalf("projects --release: %v\n%s", err, out)
		}
		if st := loadState(t); len(st.Projects) != 1 || st.Projects[0].EnrollmentID != active {
			t.Fatalf("projects after release = %+v", st.Projects)
		}
	})
}

func TestProjectsSignInNeededMessageAndInvalidStateFailure(t *testing.T) {
	t.Run("SignInNeeded recommends terma setup", func(t *testing.T) {
		routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			id, err := s.Select(stateProject(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
			if err != nil {
				return err
			}
			_, err = s.ApplyRefresh(routing.Refresh{EnrollmentID: id, Epoch: 0, Failure: routing.SignIn})
			return err
		})
		text, err := runTerma(t, "projects")
		if err != nil {
			t.Fatalf("projects: %v\n%s", err, text)
		}
		if !strings.Contains(flat(text), "! Signed out Acme API. Run `terma setup` to sign in again.") || strings.Contains(text, "--org") {
			t.Errorf("unexpected SignInNeeded wording:\n%s", text)
		}
	})

	t.Run("missing routing state fails closed", func(t *testing.T) {
		f := newFakeAuth(t)
		authSandbox(t, f)
		sandboxMachine(t)
		t.Setenv("TERMA_POLICY_STUB", "")
		if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := projectsJSON(t); err == nil || !strings.Contains(err.Error(), "no routing state") {
			t.Fatalf("err = %v, want missing routing state error", err)
		}
	})

	t.Run("unreadable routing state fails closed", func(t *testing.T) {
		routedMachine(t, "alice", nil)
		path, _ := routing.StatePath(testApp.stateDir, config.DefaultProfile)
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := projectsJSON(t, "--select", "Acme API"); err == nil || !strings.Contains(err.Error(), "cannot be read") {
			t.Fatalf("err = %v, want unreadable routing state error", err)
		}
	})

	t.Run("interactive checklist cancellation changes nothing", func(t *testing.T) {
		routedMachine(t, "alice", nil)
		prevAsk, prevForm := testApp.canAsk, testApp.runForm
		t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
		testApp.canAsk = func() bool { return true }
		testApp.runForm = func(*prompt.Form) ([]prompt.Item, error) {
			return nil, prompt.ErrCancelled
		}
		out, err := runTerma(t, "projects")
		if err != nil || !strings.Contains(out, "Cancelled. Nothing was changed.") {
			t.Fatalf("cancel = (%q, %v)", out, err)
		}
	})

	t.Run("duplicate project names across organizations require an id", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", nil)
		dupA := project{ID: "dddddddd-0000-4000-8000-000000000001", Name: "Platform"}
		dupB := project{ID: "dddddddd-0000-4000-8000-000000000002", Name: "Platform"}
		f.projects = map[string][]project{
			orgA().ID: {dupA},
			orgB().ID: {dupB},
		}
		f.policyBodies[dupA.ID] = policyBody("github.com/acme/api")
		f.policyBodies[dupB.ID] = policyBody("github.com/beta/core")

		if _, _, err := projectsJSON(t, "--select", "Platform"); err == nil || !strings.Contains(err.Error(), "matches several") {
			t.Fatalf("duplicate --select err = %v, want ambiguity error", err)
		}
		if _, out, err := projectsJSON(t, "--select", dupB.ID); err != nil {
			t.Fatalf("--select by id: %v\n%s", err, out)
		}
		st, _, _ := routing.Load(testApp.stateDir, config.DefaultProfile)
		if len(st.Projects) != 1 || st.Projects[0].ProjectID != dupB.ID {
			t.Fatalf("selected projects = %+v, want only %s", st.Projects, dupB.ID)
		}
	})

	t.Run("deselect preserves shared project policy file", func(t *testing.T) {
		routedMachine(t, "alice", nil)
		if _, out, err := projectsJSON(t, "--select", "Acme API"); err != nil {
			t.Fatalf("select: %v\n%s", err, out)
		}
		path, err := config.PolicyPath(testApp.stateDir, acmeAPI)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("policy file not stored on select: %v", err)
		}
		if _, out, err := projectsJSON(t, "--deselect", "Acme API"); err != nil {
			t.Fatalf("deselect: %v\n%s", err, out)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("deselect deleted shared policy file %s: %v", path, err)
		}
	})

	t.Run("quoteArg prevents shell expansion in suggested commands", func(t *testing.T) {
		cases := []struct {
			in   string
			want string
		}{
			{"Acme", "Acme"},
			{"github.com/acme/api=Acme", "github.com/acme/api=Acme"},
			{"Project $(printf pwn)", "'Project $(printf pwn)'"},
			{"O'Reilly", `'O'\''Reilly'`},
			{"", "''"},
		}
		for _, tc := range cases {
			if got := quoteArg(tc.in); got != tc.want {
				t.Errorf("quoteArg(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

}

func TestSetupYesEnrollsEveryProjectWithoutAsking(t *testing.T) {
	f, account := routedMachine(t, "alice", nil)
	f.orgs = []organization{orgPersonal(), orgA(), orgB()}
	f.projects = map[string][]project{
		projectsPersonalOrg: {{ID: projectsPersonalProject, Name: "Personal", OrganizationID: projectsPersonalOrg}},
		orgA().ID:           projectsIn(orgA().ID),
		orgB().ID:           projectsIn(orgB().ID),
	}
	prevAsk, prevForm, prevPick := testApp.canAsk, testApp.runForm, testApp.pickOne
	t.Cleanup(func() { testApp.canAsk, testApp.runForm, testApp.pickOne = prevAsk, prevForm, prevPick })
	testApp.canAsk = func() bool { return true }
	testApp.runForm = func(*prompt.Form) ([]prompt.Item, error) {
		t.Fatal("setup --yes must not open a picker")
		return nil, nil
	}
	testApp.pickOne = func(*cobra.Command, string, []pickRow, func(string) (int, error)) (int, error) {
		t.Fatal("setup must not open a project or org picker")
		return 0, nil
	}

	out, err := runTerma(t, "setup", "--harness", "codex", "--yes")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load = %v, found=%v", err, found)
	}
	if st.Account != account {
		t.Fatalf("account = %q, want %q", st.Account, account)
	}
	var ids []string
	for _, tm := range st.Projects {
		ids = append(ids, tm.ProjectID)
	}
	for _, want := range []string{projectsAcmeWeb, betaCore, projectsPersonalProject} {
		if !slices.Contains(ids, want) {
			t.Fatalf("projects = %v, missing %s", ids, want)
		}
	}
	if !st.Projects[len(st.Projects)-1].Personal {
		t.Fatalf("last project = %+v, want Personal last", st.Projects[len(st.Projects)-1])
	}
}

func TestProjectsSelectFailsWhenPolicyCannotBePersisted(t *testing.T) {
	routedMachine(t, "u-1", nil)
	polDir := filepath.Join(testApp.stateDir, config.PoliciesDir)
	if err := os.RemoveAll(polDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(polDir, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "projects", "--select", betaCore)
	if err == nil {
		t.Fatalf("expected error when policy persistence fails, got output:\n%s", out)
	}
	if !strings.Contains(err.Error(), "save policy for") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(out, "ticked ") {
		t.Fatalf("must not report successful tick when policy persistence fails:\n%s", out)
	}
}

func TestProjectStateNoteSaysARefusedProjectIsSkipped(t *testing.T) {
	refused := projectStateNote(projectRow{Name: "Web", Selected: true, State: routing.Refused})
	if !strings.Contains(refused, "skipped") || strings.Contains(refused, "blocking") {
		t.Errorf("refused note = %q", refused)
	}
	if got := projectStateNote(projectRow{Name: "Web", Selected: true, State: routing.Suspended}); !strings.Contains(got, "blocking what it lists") {
		t.Errorf("suspended note = %q", got)
	}
}
