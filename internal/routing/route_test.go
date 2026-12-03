package routing

import (
	"slices"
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

func updated(tm Project, at time.Time) Project {
	tm.Policy.UpdatedAt = at
	return tm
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

func TestNewestPolicyWins(t *testing.T) {
	t.Parallel()
	older, newer := now.Add(-48*time.Hour), now.Add(-time.Hour)
	t.Run("the newer policy wins an overlap", func(t *testing.T) {
		s := fixture(t, updated(project("acme", "acme-platform", "github.com/shared/*"), newer),
			updated(project("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
		expect(t, s, repo("github.com/shared/api"), Send, "acme-platform")
	})
	t.Run("age beats specificity", func(t *testing.T) {
		s := fixture(t, updated(project("acme", "acme-platform", "github.com/shared/*"), newer),
			updated(project("clientco", "clientco-contractors", "github.com/shared/api"), older), personal())
		expect(t, s, repo("github.com/shared/api"), Send, "acme-platform")
	})
	t.Run("updating a policy moves it ahead of the others", func(t *testing.T) {
		s := fixture(t, updated(project("acme", "acme-platform", "github.com/shared/*"), older),
			updated(project("clientco", "clientco-contractors", "github.com/shared/*"), newer), personal())
		expect(t, s, repo("github.com/shared/api"), Send, "clientco-contractors")
		s.Projects[0].Policy.UpdatedAt = now
		expect(t, s, repo("github.com/shared/api"), Send, "acme-platform")
	})
	t.Run("a policy of unknown age never takes a dated one's repository", func(t *testing.T) {
		s := fixture(t, project("acme", "acme-platform", "github.com/shared/*"),
			updated(project("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
		expect(t, s, repo("github.com/shared/api"), Send, "clientco-contractors")
		if o := Overlaps(*s); len(o) != 1 || o[0].Winner.ProjectID != "clientco-contractors" {
			t.Fatalf("Overlaps = %+v, want clientco-contractors to win", o)
		}
	})
	t.Run("equal ages keep the order the projects were ticked in", func(t *testing.T) {
		s := fixture(t, project("acme", "acme-first", "github.com/acme/*"), project("acme", "acme-second", "github.com/acme/*"), personal())
		expect(t, s, repo("github.com/acme/api"), Send, "acme-first")
	})
	t.Run("an expired, signed-out or suspended winner holds instead of passing on", func(t *testing.T) {
		for _, block := range []func(*Project){
			func(tm *Project) { tm.Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour) },
			func(tm *Project) { tm.SignInNeeded = true },
			func(tm *Project) { tm.Refusals = 1 },
		} {
			s := fixture(t, updated(project("acme", "acme-platform", "github.com/shared/*"), newer),
				updated(project("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
			block(&s.Projects[0])
			expect(t, s, repo("github.com/shared/api"), Hold, "acme-platform")
		}
	})
	t.Run("a refused winner is passed over for the next policy, then personal", func(t *testing.T) {
		s := fixture(t, updated(project("acme", "acme-platform", "github.com/shared/*"), newer),
			updated(project("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
		s.Projects[0].Refusals = 2
		expect(t, s, repo("github.com/shared/api"), Send, "clientco-contractors")
		if o := Overlaps(*s); len(o) != 0 {
			t.Errorf("Overlaps names a refused project: %+v", o)
		}
		s.Projects[1].Refusals = 2
		expect(t, s, repo("github.com/shared/api"), Send, "personal")
	})
	t.Run("a project that stops listing a repository gives it up", func(t *testing.T) {
		s := fixture(t, updated(project("acme", "acme-platform", "github.com/shared/*"), newer),
			updated(project("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
		s.Projects[0].Policy.Repositories = []string{"github.com/acme/*"}
		expect(t, s, repo("github.com/shared/api"), Send, "clientco-contractors")
	})
	t.Run("GitLab subgroups match within a project", func(t *testing.T) {
		s := fixture(t, project("acme", "acme-platform", "gitlab.com/acme/platform/*"), personal())
		expect(t, s, repo("gitlab.com/acme/platform/api"), Send, "acme-platform")
		expect(t, s, repo("gitlab.com/acme/other"), Send, "personal")
	})
	t.Run("one normaliser for origins and entries", func(t *testing.T) {
		s := fixture(t, project("acme", "acme-platform", "GitHub.com/Acme/*"), personal())
		expect(t, s, repo("github.com/ACME/Api"), Send, "acme-platform")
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

func TestOverlaps(t *testing.T) {
	t.Parallel()
	older, newer := now.Add(-48*time.Hour), now.Add(-time.Hour)
	s := fixture(t,
		updated(project("acme", "acme-platform", "github.com/shared/*", "github.com/acme/*"), older),
		updated(project("acme", "acme-mobile", "github.com/acme/api"), older),
		updated(project("clientco", "clientco-contractors", "github.com/shared/api", "github.com/clientco/*"), newer),
		personal("github.com/shared/*"))
	got := Overlaps(*s)
	if len(got) != 2 ||
		got[0].Entry != "github.com/acme/api" || got[0].Winner.ProjectID != "acme-platform" || got[0].Other.ProjectID != "acme-mobile" ||
		got[1].Entry != "github.com/shared/api" || got[1].Winner.ProjectID != "clientco-contractors" || got[1].Other.ProjectID != "acme-platform" {
		t.Fatalf("Overlaps = %+v", got)
	}
	for _, o := range got {
		expect(t, s, repo(o.Entry), Send, o.Winner.ProjectID)
	}
}

func TestOverlapsNameOnlyTheRealWinner(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		updated(project("a", "a-project", "github.com/shared/api"), now.Add(-time.Hour)),
		updated(project("b", "b-project", "github.com/shared/api"), now.Add(-48*time.Hour)),
		updated(project("c", "c-project", "github.com/shared/api"), now.Add(-72*time.Hour)), personal())
	for _, o := range Overlaps(*s) {
		if o.Winner.ProjectID != "a-project" {
			t.Errorf("Overlaps reports %s winning %s, but a-project collects it", o.Winner.ProjectID, o.Entry)
		}
	}
	if n := len(Overlaps(*s)); n != 2 {
		t.Fatalf("Overlaps = %d, want a-project over b-project and over c-project", n)
	}
}

func TestOverlapsOnATieNameTheProjectTickedFirst(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		project("a", "a-project", "github.com/shared/api"),
		project("b", "b-project", "github.com/shared/api"),
		project("c", "c-project", "github.com/shared/api"), personal())
	got := Overlaps(*s)
	for _, o := range got {
		if o.Winner.ProjectID != "a-project" {
			t.Errorf("Overlaps reports %s winning %s over %s, but a-project collects it", o.Winner.ProjectID, o.Entry, o.Other.ProjectID)
		}
	}
	if len(got) != 2 {
		t.Fatalf("Overlaps = %+v, want a-project over b-project and over c-project", got)
	}
	expect(t, s, repo("github.com/shared/api"), Send, "a-project")
}

func TestOverlapsListEachConflictOnce(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		updated(project("a", "a-project", "github.com/o/*", "github.com/o/x"), now.Add(-time.Hour)),
		updated(project("b", "b-project", "github.com/o/x"), now.Add(-48*time.Hour)), personal())
	if got := Overlaps(*s); len(got) != 1 || got[0].Entry != "github.com/o/x" || got[0].Winner.ProjectID != "a-project" {
		t.Fatalf("Overlaps = %+v, want a-project over b-project on github.com/o/x once", got)
	}
}

func TestOrder(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		project("a", "undated"),
		updated(project("b", "old"), now.Add(-48*time.Hour)),
		updated(project("c", "new"), now.Add(-time.Hour)),
		updated(project("d", "old-too"), now.Add(-48*time.Hour)),
		updated(project("e", "refused"), now),
		personal())
	s.Projects[4].Refusals = 2
	var got []string
	for _, tm := range Order(*s) {
		got = append(got, tm.ProjectID)
	}
	if want := []string{"new", "old", "old-too", "undated", "personal"}; !slices.Equal(got, want) {
		t.Fatalf("Order = %v, want %v", got, want)
	}
}

func TestRouteFollowsOrder(t *testing.T) {
	t.Parallel()
	old := now.Add(-48 * time.Hour)
	for name, projects := range map[string][]Project{
		"newest first":      {updated(project("a", "old", "github.com/x/*"), old), updated(project("b", "new", "github.com/x/*"), now)},
		"equal ages":        {updated(project("a", "first", "github.com/x/*"), old), updated(project("b", "second", "github.com/x/*"), old)},
		"undated last":      {project("a", "undated", "github.com/x/*"), updated(project("b", "dated", "github.com/x/*"), old)},
		"all undated":       {project("a", "u1", "github.com/x/*"), project("b", "u2", "github.com/x/*")},
		"refused passed by": {updated(project("a", "refused", "github.com/x/*"), now), updated(project("b", "kept", "github.com/x/*"), old)},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t, append(projects, personal())...)
			if name == "refused passed by" {
				s.Projects[0].Refusals = 2
			}
			first := Order(*s)[0]
			expect(t, s, repo("github.com/x/api"), Send, first.ProjectID)
		})
	}
}

func TestOverlapsKeepAPartlyTakenConflict(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		updated(project("a", "mid", "github.com/x/*"), now.Add(-time.Hour)),
		updated(project("b", "old", "github.com/x/*"), now.Add(-48*time.Hour)),
		updated(project("c", "new", "github.com/x/one"), now),
		personal())
	o := Overlaps(*s)
	if !slices.ContainsFunc(o, func(v Overlap) bool {
		return v.Entry == "github.com/x/*" && v.Winner.ProjectID == "mid" && v.Other.ProjectID == "old"
	}) {
		t.Fatalf("Overlaps = %+v, want mid over old on github.com/x/*", o)
	}
}
