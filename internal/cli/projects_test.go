package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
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
	markReady(t, testApp.stateDir)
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

func TestProjectsHasNoSelectionFlags(t *testing.T) {
	cmd := commandNamed(testApp.NewRootCommand(), "projects")
	if cmd == nil {
		t.Fatal("projects command not registered")
	}
	for _, forbidden := range []string{"authorize", "org", "no-browser", "select", "deselect", "release"} {
		if fl := cmd.Flags().Lookup(forbidden); fl != nil {
			t.Errorf("terma projects exposes removed flag --%s", forbidden)
		}
	}
}

func TestProjectsShowsThePersonalProject(t *testing.T) {
	routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
		_, err := s.Select(stateProject(f, orgA().ID, projectsAcmeWeb, true, "github.com/acme/web"))
		return err
	})
	for _, args := range [][]string{{"--json"}, {"--output", "json"}} {
		stdout, stderr, err := termaRun{}.exec(t, append([]string{"projects"}, args...)...)
		if err != nil {
			t.Fatalf("projects %v: %v\n%s\n%s", args, err, stdout, stderr)
		}
		var v projectsView
		if err := json.Unmarshal([]byte(stdout), &v); err != nil {
			t.Fatalf("projects %v printed no JSON (%v):\n%s", args, err, stdout)
		}
		o, row, ok := v.row(orgA().ID, projectsAcmeWeb)
		if len(v.Organizations) != 1 || !ok || o.Type != "personal" || !row.Selected || row.State != routing.Active ||
			row.Collects != "github.com/acme/web" {
			t.Fatalf("projects %v = %+v, want the one personal project, selected and active", args, v.Organizations)
		}
	}
	text, err := runTerma(t, "projects")
	if err != nil || !strings.Contains(text, "Personal") || strings.Contains(text, "--release") {
		t.Fatalf("projects = %v\n%s", err, text)
	}
	for _, bad := range []string{"yaml", "csv", "bogus"} {
		if _, _, err := (termaRun{}).exec(t, "projects", "--output", bad); err == nil {
			t.Errorf("projects --output %s succeeded, want error", bad)
		}
	}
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
		markReady(t, testApp.stateDir)
		if _, _, err := projectsJSON(t); err == nil || !strings.Contains(err.Error(), "server key") {
			t.Fatalf("err = %v, want server key refusal", err)
		}
	})
}

func TestProjectsSignInNeededMessageAndInvalidStateFailure(t *testing.T) {
	t.Run("SignInNeeded recommends terma setup", func(t *testing.T) {
		routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
			id, err := s.Select(stateProject(f, orgA().ID, projectsAcmeWeb, true, "github.com/acme/web"))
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
		if !strings.Contains(flat(text), "! Signed out Personal. Run `terma setup` to sign in again.") {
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
		markReady(t, testApp.stateDir)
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
		if _, _, err := projectsJSON(t); err == nil || !strings.Contains(err.Error(), "cannot be read") {
			t.Fatalf("err = %v, want unreadable routing state error", err)
		}
	})
}
