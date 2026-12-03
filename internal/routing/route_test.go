package routing

import (
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

var now = time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)

const authURL = "https://auth.example"

const (
	testAccount = "0123456789abcdef"
	bobAccount  = "fedcba9876543210"
)

func project(org, id string, entries ...string) Project {
	return Project{OrganizationID: org, AuthURL: authURL, ProjectID: id, Policy: config.Policy{
		Mode: config.ModeRepo, ProjectID: id, OrganizationID: org, AuthURL: authURL, Repositories: entries, Wildcards: true, Revision: 1,
		FetchedAt: now.Add(-time.Hour),
	}}
}

func personal(entries ...string) Project {
	t := project("me", "personal", entries...)
	t.Personal = true
	if len(entries) == 0 {
		t.Policy.Mode = config.ModeGlobal
	}
	return t
}

func fixture(t *testing.T, projects ...Project) *State {
	t.Helper()
	if projects == nil {
		projects = []Project{project("acme", "acme-platform", "github.com/acme/*"), project("clientco", "clientco-contractors", "github.com/clientco/app"), personal()}
	}
	s := &State{Profile: "default", Account: testAccount}
	for _, tm := range projects {
		if _, err := s.Select(tm); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func enrollment(t *testing.T, s *State, id string) string {
	t.Helper()
	for _, tm := range s.Projects {
		if tm.ProjectID == id {
			return tm.EnrollmentID
		}
	}
	t.Fatalf("project %s is not selected", id)
	return ""
}

func repo(r string) Location { return Location{Kind: Repository, Repository: r} }

func expect(t *testing.T, s *State, loc Location, outcome Outcome, want string) {
	t.Helper()
	d := NewRouter(*s).Route(loc, now)
	got := ""
	if d.EnrollmentID != "" {
		got = s.project(d.EnrollmentID).ProjectID
	}
	if d.Outcome != outcome || got != want {
		t.Errorf("Route(%+v) = %s to %q (%s), want %s to %q", loc, d.Outcome, got, d.Reason, outcome, want)
	}
}

func TestRouteScenarios(t *testing.T) {
	t.Parallel()
	t.Run("matched", func(t *testing.T) {
		s := fixture(t)
		expect(t, s, repo("github.com/acme/api"), Send, "acme-platform")
		expect(t, s, repo("github.com/clientco/app"), Send, "clientco-contractors")
		expect(t, s, repo("github.com/clientco/other"), Send, "personal")
		expect(t, s, repo("github.com/dawson/side"), Send, "personal")
		expect(t, s, Location{Kind: OutsideGit}, Send, "personal")
	})
	t.Run("an expired, suspended or signed-out project holds, never passes on", func(t *testing.T) {
		for _, block := range []func(*Project){
			func(tm *Project) { tm.Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour) },
			func(tm *Project) { tm.Refusals = 1 },
			func(tm *Project) { tm.SignInNeeded = true },
		} {
			s := fixture(t)
			block(&s.Projects[0])
			expect(t, s, repo("github.com/acme/api"), Hold, "acme-platform")
		}
	})
	t.Run("unticking a project hands its repositories to personal", func(t *testing.T) {
		s := fixture(t)
		s.Deselect(enrollment(t, s, "acme-platform"))
		expect(t, s, repo("github.com/acme/api"), Send, "personal")
	})
	t.Run("a narrowed personal policy", func(t *testing.T) {
		s := fixture(t, project("acme", "acme-platform", "github.com/acme/*"), personal("github.com/dawson/terma"))
		expect(t, s, repo("github.com/dawson/side"), Drop, "")
		expect(t, s, repo("github.com/dawson/terma"), Send, "personal")
		expect(t, s, Location{Kind: OutsideGit}, Drop, "")
	})
	t.Run("nothing ticked matches", func(t *testing.T) {
		s := fixture(t, project("acme", "acme-platform", "github.com/acme/*"))
		expect(t, s, repo("github.com/dawson/side"), Drop, "")
		expect(t, s, Location{Kind: OutsideGit}, Drop, "")
	})
	t.Run("an organization's collect-everything policy collects nothing", func(t *testing.T) {
		s := fixture(t)
		_, err := s.ApplyRefresh(Refresh{EnrollmentID: s.Projects[0].EnrollmentID, Policy: &config.Policy{
			Mode: config.ModeGlobal, ProjectID: "acme-platform", OrganizationID: "acme", AuthURL: authURL, Revision: 2, FetchedAt: now,
		}})
		must(t, err)
		expect(t, s, repo("github.com/acme/api"), Send, "personal")
		expect(t, s, Location{Kind: OutsideGit}, Send, "personal")
	})
}

func TestUnknownGoesToPersonalOnlyWhenNothingElseCouldClaimIt(t *testing.T) {
	t.Parallel()
	unknown := Location{Kind: Unknown}
	expect(t, fixture(t), unknown, Hold, "")

	alone := &State{Profile: "default"}
	if _, err := alone.Select(personal()); err != nil {
		t.Fatal(err)
	}
	expect(t, alone, unknown, Send, "personal")
	expect(t, alone, Location{Kind: Unknown, Narrow: true}, Hold, "")

	alone.Projects[0].SignInNeeded = true
	expect(t, alone, unknown, Hold, "")
}
