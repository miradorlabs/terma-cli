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
	teamsAcmeWeb      = "aaaaaaaa-0000-4000-8000-000000000001"
	acmeAPI           = "aaaaaaaa-0000-4000-8000-000000000002"
	betaCore          = "bbbbbbbb-0000-4000-8000-000000000001"
	teamsPersonalOrg  = "11111111-1111-4111-8111-111111111111"
	teamsPersonalTeam = "eeeeeeee-0000-4000-8000-000000000001"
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

func routedMachine(t *testing.T, user string, seed func(*fakeAuth, *routing.State) error) (*fakeAuth, string) {
	t.Helper()
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	f.policyBodies = map[string]string{
		teamsAcmeWeb:      policyBody("github.com/acme/web"),
		acmeAPI:           policyBody("github.com/acme/api"),
		betaCore:          policyBody("github.com/beta/core"),
		teamsPersonalTeam: globalBody,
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

func stateTeam(f *fakeAuth, org, team string, personal bool, repos ...string) routing.Team {
	pol := config.Policy{
		Mode: config.ModeRepo, Repositories: repos, Revision: 1, FetchedAt: time.Now().UTC(),
		OrganizationID: org, AuthURL: f.srv.URL, TeamID: team, GitHooks: true,
	}
	if personal && len(repos) == 0 {
		pol.Mode = config.ModeGlobal
	}
	pol.Default, pol.DefaultKnown = personal, true
	return routing.Team{OrganizationID: org, AuthURL: f.srv.URL, TeamID: team, Personal: personal, Policy: pol}
}

func teamsJSON(t *testing.T, args ...string) (teamsView, string, error) {
	t.Helper()
	stdout, stderr, err := termaRun{}.exec(t, append([]string{"projects", "--json"}, args...)...)
	var v teamsView
	if err == nil {
		if jerr := json.Unmarshal([]byte(stdout), &v); jerr != nil {
			t.Fatalf("teams --json printed no JSON (%v):\n%s\n%s", jerr, stdout, stderr)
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

func (v teamsView) row(team string) (teamRow, bool) {
	if i := slices.IndexFunc(v.Projects, func(t teamRow) bool { return t.ID == team }); i >= 0 {
		return v.Projects[i], true
	}
	return teamRow{}, false
}

func TestTeamsHasNoAuthorizeOrOrgReauthFlags(t *testing.T) {
	cmd := commandNamed(testApp.NewRootCommand(), "projects")
	if cmd == nil {
		t.Fatal("teams command not registered")
	}
	for _, forbidden := range []string{"authorize", "org", "no-browser"} {
		if fl := cmd.Flags().Lookup(forbidden); fl != nil {
			t.Errorf("terma projects exposes removed flag --%s", forbidden)
		}
	}
}

func TestTeamsHonorsPersistentOutputFlag(t *testing.T) {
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
		t.Fatalf("teams --output json: %v\n%s\n%s", err, stdout, stderr)
	}
	var v teamsView
	if err := json.Unmarshal([]byte(stdout), &v); err != nil {
		t.Fatalf("teams --output json emitted non-JSON (%v):\n%s", err, stdout)
	}
	if _, ok := v.row(acmeAPI); !ok {
		t.Fatalf("teams --output json missing Acme API: %+v", v.Projects)
	}
	for _, bad := range []string{"yaml", "csv", "bogus"} {
		_, _, err := termaRun{}.exec(t, "projects", "--output", bad)
		if err == nil {
			t.Errorf("teams --output %s succeeded, want error", bad)
		}
	}
}

func personalProjects() map[string][]project {
	return map[string][]project{
		orgA().ID: projectsIn(orgA().ID),
		orgB().ID: projectsIn(orgB().ID),
	}
}

func TestProjectsListsOnlyThePersonalWorkspaceAndHidesProjectNotFound(t *testing.T) {
	f, _ := routedMachine(t, "alice", nil)
	f.projects = personalProjects()
	f.goneTeams = map[string]bool{teamsAcmeWeb: true}
	f.forbiddenTeams = map[string]bool{acmeAPI: true}

	v, out, err := teamsJSON(t)
	if err != nil {
		t.Fatalf("projects: %v\n%s", err, out)
	}
	if strings.Contains(out, `"organizations"`) || strings.Contains(out, "Beta Labs") {
		t.Fatalf("projects --json lists organizations:\n%s", out)
	}
	if len(v.Projects) != 2 || v.Projects[0].ID != teamsPersonalTeam || !v.Projects[0].Default {
		t.Fatalf("projects = %+v, want the default project first and Acme API", v.Projects)
	}
	if _, ok := v.row(teamsAcmeWeb); ok {
		t.Error("project returning 403 PROJECT_NOT_FOUND should be hidden")
	}
	if api, ok := v.row(acmeAPI); !ok || api.Unreadable == "" || api.Default {
		t.Errorf("project returning bare 403 = %+v (listed=%v), want unreadable", api, ok)
	}
	if _, ok := v.row(betaCore); ok {
		t.Error("a project outside the personal workspace is listed")
	}
	if pers, ok := v.row(teamsPersonalTeam); !ok || pers.Collects != personalCollects {
		t.Errorf("default project = %+v (listed=%v)", pers, ok)
	}

	f.forbiddenTeams = nil
	text, err := runTerma(t, "projects")
	if err != nil {
		t.Fatalf("projects text: %v\n%s", err, text)
	}
	if !strings.Contains(flat(text), "! Sending to Nowhere. Nothing is sent.") || strings.Contains(text, "[ ]") || strings.Contains(text, personalCollects) {
		t.Errorf("text output is not the short summary:\n%s", text)
	}
	if strings.Contains(text, "--authorize") || strings.Contains(text, "--org") || strings.Contains(text, "Acme ›") {
		t.Errorf("text output mentions organizations or removed flags:\n%s", text)
	}
}

func TestProjectsListsConcurrentlyBoundedAndInOrder(t *testing.T) {
	const nTeams = 9
	var projects []project
	for j := range nTeams {
		projects = append(projects, project{ID: fmt.Sprintf("dddddddd-0000-4000-8000-%012d", j), Name: fmt.Sprintf("Team %d", j), OrganizationID: orgA().ID})
	}
	f, _ := routedMachine(t, "alice", nil)
	f.projects = map[string][]project{orgA().ID: projects}
	for j, p := range projects {
		f.policyBodies[p.ID] = policyBody(fmt.Sprintf("github.com/o/t%d", j))
	}
	var inFlight, peak atomic.Int32
	f.slow = func(r *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for m := peak.Load(); n > m && !peak.CompareAndSwap(m, n); m = peak.Load() {
		}
		delay := time.Millisecond
		if team := r.URL.Query().Get("project_id"); team != "" {
			var j int
			_, _ = fmt.Sscanf(team, "dddddddd-0000-4000-8000-%012d", &j)
			delay = time.Duration(nTeams-j) * 3 * time.Millisecond
		}
		time.Sleep(delay)
	}

	v, out, err := teamsJSON(t)
	if err != nil {
		t.Fatalf("projects: %v\n%s", err, out)
	}
	if peak.Load() < 2 || peak.Load() > listLimit {
		t.Errorf("peak concurrent requests = %d, want between 2 and %d", peak.Load(), listLimit)
	}
	if len(v.Projects) != nTeams {
		t.Fatalf("got %d projects, want %d", len(v.Projects), nTeams)
	}
	for j, tm := range v.Projects {
		if tm.ID != projects[j].ID || tm.Collects != fmt.Sprintf("github.com/o/t%d", j) {
			t.Errorf("project[%d] = %+v, want %s", j, tm, projects[j].ID)
		}
	}
}

func TestProjectsAnnotatesAnInaccessibleWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name           string
		projectsDenied bool
	}{
		{name: "projects endpoint returns ORG_NOT_ACCESSIBLE", projectsDenied: true},
		{name: "policy endpoint returns ORG_NOT_ACCESSIBLE", projectsDenied: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := routedMachine(t, "alice", nil)
			f.projects = personalProjects()
			if tc.projectsDenied {
				f.orgGone = orgA().ID
			} else {
				f.orgGonePolicyOnly = orgA().ID
			}

			v, out, err := teamsJSON(t)
			if err != nil {
				t.Fatalf("projects: %v\n%s", err, out)
			}
			if tc.projectsDenied {
				if v.Unlisted != orgInaccessibleNote || len(v.Projects) != 0 {
					t.Fatalf("projects = %+v (unlisted %q), want none with the workspace note", v.Projects, v.Unlisted)
				}
			} else if api, ok := v.row(acmeAPI); !ok || api.Unreadable != orgInaccessibleNote {
				t.Fatalf("Acme API = %+v (ok=%v), want unreadable with the workspace note", api, ok)
			}
			text, err := runTerma(t, "projects")
			if err != nil {
				t.Fatalf("projects text: %v\n%s", err, text)
			}
			if !strings.Contains(text, "Sending to") {
				t.Errorf("unexpected text output:\n%s", text)
			}
			if _, _, err := teamsJSON(t, "--select", acmeAPI); err == nil {
				t.Error("selecting a project in an inaccessible workspace should fail")
			}
		})
	}
}

func TestTeamsPreservesFreshGlobalPolicyOverStaleState(t *testing.T) {
	f, _ := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
		_, err := s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
		return err
	})
	f.policyBodies[acmeAPI] = `{"policy":{"version":"1.1","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"git_hooks":false,"global":{}}},"revision":4,"updated_at":"2026-11-02T00:00:00Z"}`

	v, out, err := teamsJSON(t)
	if err != nil {
		t.Fatalf("teams: %v\n%s", err, out)
	}
	row, ok := v.row(acmeAPI)
	if !ok {
		t.Fatal("Acme API row missing")
	}
	if len(row.Entries) != 0 || row.GitHooks || row.Collects != "nothing until repositories are chosen for it" {
		t.Fatalf("fresh global policy overwritten by stale state: %+v", row)
	}
}

func TestTeamsSelectRefreshesViewWhenPolicyChangesBetweenListAndTick(t *testing.T) {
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
		t.Fatalf("teams --yes: %v\n%s\n%s", err, stdout, stderr)
	}
	st := loadState(t)
	if len(st.Teams) != 2 || !st.Teams[1].Personal || !slices.Equal(st.Teams[0].Policy.Repositories, []string{"github.com/acme/payments"}) {
		t.Fatalf("ticked a stale policy, or left out the default: %+v\n%s", st.Teams, stdout)
	}
}

func TestTeamsCASRejectsStaleConsentAndAccountSwitch(t *testing.T) {
	t.Run("stale consent generation rejects Alice's open session", func(t *testing.T) {
		f, aliceAccount := routedMachine(t, "alice", nil)
		prevAsk, prevForm := testApp.canAsk, testApp.runForm
		t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
		testApp.canAsk = func() bool { return true }
		testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
			cur := loadState(t)
			if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, cur.ExpectConsent(), func(s *routing.State) error {
				_, err := s.Select(stateTeam(f, orgB().ID, betaCore, false, "github.com/beta/core"))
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
		if st.Account != aliceAccount || len(st.Teams) != 1 || st.Teams[0].TeamID != betaCore {
			t.Fatalf("stale consent was replayed into state: %+v", st)
		}
	})

	t.Run("cross-account switch to Bob rejects Alice's open session", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			_, err := s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
			return err
		})
		bobCred := storedSessionOf(f, "bob")
		bobAccount := bobCred.Account()

		prevAsk, prevForm := testApp.canAsk, testApp.runForm
		t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
		testApp.canAsk = func() bool { return true }
		testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
			if _, err := routing.Replace(testApp.stateDir, config.DefaultProfile, nil, bobAccount, func(s *routing.State) error {
				_, err := s.Select(stateTeam(f, orgB().ID, betaCore, false, "github.com/beta/core"))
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
		if st.Account != bobAccount || len(st.Teams) != 1 || st.Teams[0].TeamID != betaCore {
			t.Fatalf("Bob's routing state was modified by Alice's stale session: %+v", st)
		}
	})

	t.Run("background policy refresh does not break Alice's open session", func(t *testing.T) {
		var enrID string
		f, aliceAccount := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			var err error
			enrID, err = s.Select(stateTeam(f, orgA().ID, teamsAcmeWeb, false, "github.com/acme/web"))
			return err
		})

		prevAsk, prevForm := testApp.canAsk, testApp.runForm
		t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
		testApp.canAsk = func() bool { return true }
		testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
			pol := config.Policy{
				Mode: config.ModeRepo, Repositories: []string{"github.com/acme/web", "github.com/acme/web2"},
				Revision: 5, FetchedAt: time.Now().UTC(), OrganizationID: orgA().ID, AuthURL: f.srv.URL, TeamID: teamsAcmeWeb,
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
			t.Fatalf("teams across background refresh failed: %v\n%s\n%s", err, stdout, stderr)
		}
		st := loadState(t)
		if len(st.Teams) != 3 {
			t.Fatalf("teams = %+v, want 2 and the default", st.Teams)
		}
		tm, ok := st.Team(enrID)
		if !ok || tm.Policy.Revision != 5 || len(tm.Policy.Repositories) != 2 {
			t.Fatalf("background refreshed policy lost: %+v", tm)
		}
	})

	t.Run("startup refuses when live sign-in belongs to another account", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", nil)
		if err := saveSignIn(testApp.dir, storedSessionOf(f, "bob")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := teamsJSON(t, "--select", acmeAPI); !errors.Is(err, routing.ErrAccountMismatch) {
			t.Fatalf("got err = %v, want routing.ErrAccountMismatch", err)
		}
		if st := loadState(t); len(st.Teams) != 0 {
			t.Fatalf("team ticked despite account mismatch: %+v", st.Teams)
		}
	})
}

func TestTeamsRefusesServerKeyProfiles(t *testing.T) {
	t.Run("TERMA_API_KEY env", func(t *testing.T) {
		routedMachine(t, "alice", nil)
		t.Setenv("TERMA_API_KEY", testServerKey)
		if _, _, err := teamsJSON(t); err == nil || !strings.Contains(err.Error(), "server key") {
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
		if _, _, err := teamsJSON(t); err == nil || !strings.Contains(err.Error(), "server key") {
			t.Fatalf("err = %v, want server key refusal", err)
		}
	})

	t.Run("no_person routing state", func(t *testing.T) {
		f := newFakeAuth(t)
		authSandbox(t, f)
		sandboxMachine(t)
		t.Setenv("TERMA_POLICY_STUB", "")
		if _, err := routing.Create(testApp.stateDir, config.DefaultProfile, sendas.NoPersonLane, func(s *routing.State) error {
			_, err := s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := teamsJSON(t); err == nil || !strings.Contains(err.Error(), "server key") {
			t.Fatalf("err = %v, want server key refusal", err)
		}
	})
}

func TestTeamsSelectWildcardOverlapGlobalAndNoKeyMinting(t *testing.T) {
	t.Run("select wildcard mints no key", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", nil)
		f.policyBodies[acmeAPI] = wildcardPolicyBody("github.com/acme/*")
		_, out, err := teamsJSON(t, "--select", "Acme API")
		if err != nil {
			t.Fatalf("teams --select: %v\n%s", err, out)
		}
		st := loadState(t)
		if len(st.Teams) != 2 || !st.Teams[1].Personal || !st.Teams[0].Policy.Wildcards || !slices.Equal(st.Teams[0].Policy.Repositories, []string{"github.com/acme/*"}) {
			t.Fatalf("ticked wildcard team = %+v", st.Teams)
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
			tm := stateTeam(f, orgA().ID, betaCore, false, "github.com/acme/api")
			tm.Policy.UpdatedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			_, err := s.Select(tm)
			return err
		})
		f.projects = workspace()
		f.policyBodies[acmeAPI] = wildcardPolicyBody("github.com/acme/*")
		v, out, err := teamsJSON(t, "--select", "Acme API")
		if err != nil {
			t.Fatalf("teams --select: %v\n%s", err, out)
		}
		if len(v.Overlaps) != 1 || v.Overlaps[0].Entry != "github.com/acme/api" || !strings.Contains(v.Overlaps[0].Team, "Beta") {
			t.Fatalf("overlaps = %+v, want github.com/acme/api to Beta Core", v.Overlaps)
		}
		if len(v.Order) != 3 || !strings.Contains(v.Order[0], "Beta") || !strings.Contains(v.Order[1], "Acme API") || !strings.Contains(v.Order[2], "Default") {
			t.Fatalf("order = %v, want Beta Core, Acme API, then the default", v.Order)
		}
		text, err := runTerma(t, "projects")
		if err != nil || !strings.Contains(flat(text), "! Conflict 'Beta Core' and 'Acme API' list the same repository.") || !strings.Contains(text, conflictStep) || strings.Contains(text, "Routing order") {
			t.Fatalf("teams text lacks the one conflict line (%v):\n%s", err, text)
		}
	})

	t.Run("a global policy on a project other than the default is downgraded to empty repo mode", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", nil)
		f.policyBodies[acmeAPI] = globalBody
		v, out, err := teamsJSON(t, "--select", "Acme API")
		if err != nil {
			t.Fatalf("teams --select: %v\n%s", err, out)
		}
		if st := loadState(t); len(st.Teams) != 2 || st.Teams[0].Policy.Global() || len(st.Teams[0].Policy.Repositories) != 0 || !st.Teams[1].Personal {
			t.Fatalf("state = %+v", st.Teams)
		}
		if !slices.ContainsFunc(v.Warnings, func(w string) bool { return strings.Contains(w, "collects nothing until repositories are chosen") }) {
			t.Errorf("warnings = %v", v.Warnings)
		}
	})
}

func TestTeamsDeselectAndReleaseRequiresBlockedState(t *testing.T) {
	t.Run("deselect leaves personal", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			if _, err := s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/*")); err != nil {
				return err
			}
			_, err := s.Select(stateTeam(f, teamsPersonalOrg, teamsPersonalTeam, true))
			return err
		})
		f.projects = workspace(defaultProject())

		_, out, err := teamsJSON(t, "--deselect", acmeAPI)
		if err != nil {
			t.Fatalf("teams --deselect: %v\n%s", err, out)
		}
		if st := loadState(t); len(st.Teams) != 1 || !st.Teams[0].Personal {
			t.Fatalf("state after deselect = %+v", st)
		}
	})

	t.Run("release removes only suspended or refused teams", func(t *testing.T) {
		var active, refused string
		routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			var err error
			if active, err = s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api")); err != nil {
				return err
			}
			if refused, err = s.Select(stateTeam(f, orgA().ID, teamsAcmeWeb, false, "github.com/acme/web")); err != nil {
				return err
			}
			for _, epoch := range []int64{0, 1} {
				if _, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: refused, Epoch: epoch, Failure: routing.Terminal}); err != nil {
					return err
				}
			}
			return nil
		})
		if _, _, err := teamsJSON(t, "--release", active); err == nil || !strings.Contains(err.Error(), "not suspended or refused") {
			t.Fatalf("releasing an active team = %v", err)
		}
		if _, out, err := teamsJSON(t, "--release", refused); err != nil {
			t.Fatalf("teams --release: %v\n%s", err, out)
		}
		if st := loadState(t); len(st.Teams) != 2 || st.Teams[0].EnrollmentID != active || !st.Teams[1].Personal {
			t.Fatalf("teams after release = %+v", st.Teams)
		}
	})
}

func TestTeamsSignInNeededMessageAndInvalidStateFailure(t *testing.T) {
	t.Run("SignInNeeded recommends terma setup", func(t *testing.T) {
		routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			id, err := s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
			if err != nil {
				return err
			}
			_, err = s.ApplyRefresh(routing.Refresh{EnrollmentID: id, Epoch: 0, Failure: routing.SignIn})
			return err
		})
		text, err := runTerma(t, "projects")
		if err != nil {
			t.Fatalf("teams: %v\n%s", err, text)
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
		if _, _, err := teamsJSON(t); err == nil || !strings.Contains(err.Error(), "no routing state") {
			t.Fatalf("err = %v, want missing routing state error", err)
		}
	})

	t.Run("unreadable routing state fails closed", func(t *testing.T) {
		routedMachine(t, "alice", nil)
		path, _ := routing.StatePath(testApp.stateDir, config.DefaultProfile)
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := teamsJSON(t, "--select", "Acme API"); err == nil || !strings.Contains(err.Error(), "cannot be read") {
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

	t.Run("duplicate project names require an id", func(t *testing.T) {
		f, _ := routedMachine(t, "alice", nil)
		dupA := project{ID: "dddddddd-0000-4000-8000-000000000001", Name: "Platform", OrganizationID: orgA().ID}
		dupB := project{ID: "dddddddd-0000-4000-8000-000000000002", Name: "Platform", OrganizationID: orgA().ID}
		f.projects = map[string][]project{orgA().ID: {dupA, dupB, defaultProject()}}
		f.policyBodies[dupA.ID] = policyBody("github.com/acme/api")
		f.policyBodies[dupB.ID] = policyBody("github.com/beta/core")

		if _, _, err := teamsJSON(t, "--select", "Platform"); err == nil || !strings.Contains(err.Error(), "matches several") {
			t.Fatalf("duplicate --select err = %v, want ambiguity error", err)
		}
		if _, out, err := teamsJSON(t, "--select", dupB.ID); err != nil {
			t.Fatalf("--select by id: %v\n%s", err, out)
		}
		st, _, _ := routing.Load(testApp.stateDir, config.DefaultProfile)
		if !slices.Equal(teamIDs(st), []string{dupB.ID, teamsPersonalTeam}) {
			t.Fatalf("selected teams = %+v, want only %s and the default", st.Teams, dupB.ID)
		}
	})

	t.Run("deselect preserves shared team policy file", func(t *testing.T) {
		routedMachine(t, "alice", nil)
		if _, out, err := teamsJSON(t, "--select", "Acme API"); err != nil {
			t.Fatalf("select: %v\n%s", err, out)
		}
		path, err := config.PolicyPath(testApp.stateDir, acmeAPI)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("policy file not stored on select: %v", err)
		}
		if _, out, err := teamsJSON(t, "--deselect", "Acme API"); err != nil {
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
			{"Team $(printf pwn)", "'Team $(printf pwn)'"},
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

func TestSetupYesEnrollsEveryTeamWithoutAsking(t *testing.T) {
	f, account := routedMachine(t, "alice", nil)
	f.projects = workspace(defaultProject())
	f.policyBodies[teamsPersonalTeam] = defaultGlobalBody
	prevAsk, prevForm, prevPick := testApp.canAsk, testApp.runForm, testApp.pickOne
	t.Cleanup(func() { testApp.canAsk, testApp.runForm, testApp.pickOne = prevAsk, prevForm, prevPick })
	testApp.canAsk = func() bool { return true }
	testApp.runForm = func(*prompt.Form) ([]prompt.Item, error) {
		t.Fatal("setup --yes must not open a picker")
		return nil, nil
	}
	testApp.pickOne = func(*cobra.Command, string, []pickRow, func(string) (int, error)) (int, error) {
		t.Fatal("setup must not open a team or org picker")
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
	for _, tm := range st.Teams {
		ids = append(ids, tm.TeamID)
	}
	for _, want := range []string{teamsAcmeWeb, betaCore, teamsPersonalTeam} {
		if !slices.Contains(ids, want) {
			t.Fatalf("teams = %v, missing %s", ids, want)
		}
	}
	if !st.Teams[len(st.Teams)-1].Personal {
		t.Fatalf("last team = %+v, want Personal last", st.Teams[len(st.Teams)-1])
	}
}

func TestTeamsSelectFailsWhenPolicyCannotBePersisted(t *testing.T) {
	f, _ := routedMachine(t, "u-1", nil)
	f.projects = workspace()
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

func TestTeamStateNoteSaysARefusedTeamIsSkipped(t *testing.T) {
	refused := teamStateNote(teamRow{Name: "Web", Selected: true, State: routing.Refused})
	if !strings.Contains(refused, "skipped") || strings.Contains(refused, "blocking") {
		t.Errorf("refused note = %q", refused)
	}
	if got := teamStateNote(teamRow{Name: "Web", Selected: true, State: routing.Suspended}); !strings.Contains(got, "blocking what it lists") {
		t.Errorf("suspended note = %q", got)
	}
}

func TestProjectsJSONNamesEveryRowsDefaultAndAnEmptyList(t *testing.T) {
	f, _ := routedMachine(t, "alice", nil)
	f.projects = workspace(defaultProject())
	f.policyBodies[teamsPersonalTeam] = defaultGlobalBody
	_, out, err := teamsJSON(t)
	if err != nil {
		t.Fatalf("projects: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"default": false`) || !strings.Contains(out, `"default": true`) {
		t.Fatalf("projects --json leaves out a row's default flag:\n%s", out)
	}
	f.projectsUnavailable = true
	_, out, err = teamsJSON(t)
	if err != nil {
		t.Fatalf("projects with no listing: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"projects": []`) {
		t.Fatalf("projects --json with nothing listed or selected = %s, want an empty list", out)
	}
}
