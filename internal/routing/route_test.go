package routing

import (
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

var now = time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)

const authURL = "https://auth.example"

const (
	testAccount = "0123456789abcdef"
	bobAccount  = "fedcba9876543210"
)

func team(org, id string, entries ...string) Team {
	return Team{OrganizationID: org, AuthURL: authURL, TeamID: id, Policy: config.Policy{
		Mode: config.ModeRepo, TeamID: id, OrganizationID: org, AuthURL: authURL, Repositories: entries, Wildcards: true, Revision: 1,
		FetchedAt: now.Add(-time.Hour),
	}}
}

func personal(entries ...string) Team {
	t := team("me", "personal", entries...)
	t.Personal, t.Policy.Default = true, true
	if len(entries) == 0 {
		t.Policy.Mode = config.ModeGlobal
	}
	return t
}

func fixture(t *testing.T, teams ...Team) *State {
	t.Helper()
	if teams == nil {
		teams = []Team{team("acme", "acme-platform", "github.com/acme/*"), team("clientco", "clientco-contractors", "github.com/clientco/app"), personal()}
	}
	s := &State{Profile: "default", Account: testAccount}
	for _, tm := range teams {
		if _, err := s.Select(tm); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func updated(tm Team, at time.Time) Team {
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
	for _, tm := range s.Teams {
		if tm.TeamID == id {
			return tm.EnrollmentID
		}
	}
	t.Fatalf("team %s is not selected", id)
	return ""
}

func repo(r string) Location { return Location{Kind: Repository, Repository: r} }

func expect(t *testing.T, s *State, loc Location, outcome Outcome, want string) {
	t.Helper()
	d := NewRouter(*s).Route(loc, now)
	got := ""
	if d.EnrollmentID != "" {
		got = s.team(d.EnrollmentID).TeamID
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
	t.Run("an expired, suspended or signed-out team holds, never passes on", func(t *testing.T) {
		for _, block := range []func(*Team){
			func(tm *Team) { tm.Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour) },
			func(tm *Team) { tm.Refusals = 1 },
			func(tm *Team) { tm.SignInNeeded = true },
		} {
			s := fixture(t)
			block(&s.Teams[0])
			expect(t, s, repo("github.com/acme/api"), Hold, "acme-platform")
		}
	})
	t.Run("unticking a team hands its repositories to personal", func(t *testing.T) {
		s := fixture(t)
		s.Deselect(enrollment(t, s, "acme-platform"))
		expect(t, s, repo("github.com/acme/api"), Send, "personal")
	})
	t.Run("a repo-mode default holds what it does not list", func(t *testing.T) {
		s := fixture(t, team("acme", "acme-platform", "github.com/acme/*"), personal("github.com/dawson/terma"))
		expect(t, s, repo("github.com/dawson/side"), Hold, "")
		expect(t, s, repo("github.com/dawson/terma"), Send, "personal")
		expect(t, s, Location{Kind: OutsideGit}, Hold, "")
		if d := NewRouter(*s).Route(Location{Kind: OutsideGit}, now); d.Reason != ReasonNoDefault {
			t.Fatalf("outside git with a repo-mode default = %+v, want held for a default that can take it", d)
		}
	})
	t.Run("nothing ticked matches", func(t *testing.T) {
		s := fixture(t, team("acme", "acme-platform", "github.com/acme/*"))
		expect(t, s, repo("github.com/dawson/side"), Hold, "")
		expect(t, s, Location{Kind: OutsideGit}, Hold, "")
	})
	t.Run("a server key's state drops what its project does not list", func(t *testing.T) {
		s := fixture(t, team("acme", "acme-platform", "github.com/acme/*"))
		s.Account = sendas.NoPersonLane
		expect(t, s, repo("github.com/dawson/side"), Drop, "")
		expect(t, s, Location{Kind: OutsideGit}, Drop, "")
		if TakesUnplaced(*s) {
			t.Fatal("a server key's state with no default takes unplaced records")
		}
	})
	t.Run("an organization's collect-everything policy collects nothing", func(t *testing.T) {
		s := fixture(t)
		_, err := s.ApplyRefresh(Refresh{EnrollmentID: s.Teams[0].EnrollmentID, Policy: &config.Policy{
			Mode: config.ModeGlobal, TeamID: "acme-platform", OrganizationID: "acme", AuthURL: authURL, Revision: 2, FetchedAt: now,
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
		s := fixture(t, updated(team("acme", "acme-platform", "github.com/shared/*"), newer),
			updated(team("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
		expect(t, s, repo("github.com/shared/api"), Send, "acme-platform")
	})
	t.Run("age beats specificity", func(t *testing.T) {
		s := fixture(t, updated(team("acme", "acme-platform", "github.com/shared/*"), newer),
			updated(team("clientco", "clientco-contractors", "github.com/shared/api"), older), personal())
		expect(t, s, repo("github.com/shared/api"), Send, "acme-platform")
	})
	t.Run("updating a policy moves it ahead of the others", func(t *testing.T) {
		s := fixture(t, updated(team("acme", "acme-platform", "github.com/shared/*"), older),
			updated(team("clientco", "clientco-contractors", "github.com/shared/*"), newer), personal())
		expect(t, s, repo("github.com/shared/api"), Send, "clientco-contractors")
		s.Teams[0].Policy.UpdatedAt = now
		expect(t, s, repo("github.com/shared/api"), Send, "acme-platform")
	})
	t.Run("a policy of unknown age never takes a dated one's repository", func(t *testing.T) {
		s := fixture(t, team("acme", "acme-platform", "github.com/shared/*"),
			updated(team("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
		expect(t, s, repo("github.com/shared/api"), Send, "clientco-contractors")
		if o := Overlaps(*s); len(o) != 1 || o[0].Winner.TeamID != "clientco-contractors" {
			t.Fatalf("Overlaps = %+v, want clientco-contractors to win", o)
		}
	})
	t.Run("equal ages keep the order the teams were ticked in", func(t *testing.T) {
		s := fixture(t, team("acme", "acme-first", "github.com/acme/*"), team("acme", "acme-second", "github.com/acme/*"), personal())
		expect(t, s, repo("github.com/acme/api"), Send, "acme-first")
	})
	t.Run("an expired, signed-out or suspended winner holds instead of passing on", func(t *testing.T) {
		for _, block := range []func(*Team){
			func(tm *Team) { tm.Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour) },
			func(tm *Team) { tm.SignInNeeded = true },
			func(tm *Team) { tm.Refusals = 1 },
		} {
			s := fixture(t, updated(team("acme", "acme-platform", "github.com/shared/*"), newer),
				updated(team("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
			block(&s.Teams[0])
			expect(t, s, repo("github.com/shared/api"), Hold, "acme-platform")
		}
	})
	t.Run("a refused winner is passed over for the next policy, then personal", func(t *testing.T) {
		s := fixture(t, updated(team("acme", "acme-platform", "github.com/shared/*"), newer),
			updated(team("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
		s.Teams[0].Refusals = 2
		expect(t, s, repo("github.com/shared/api"), Send, "clientco-contractors")
		if o := Overlaps(*s); len(o) != 0 {
			t.Errorf("Overlaps names a refused team: %+v", o)
		}
		s.Teams[1].Refusals = 2
		expect(t, s, repo("github.com/shared/api"), Send, "personal")
	})
	t.Run("a team that stops listing a repository gives it up", func(t *testing.T) {
		s := fixture(t, updated(team("acme", "acme-platform", "github.com/shared/*"), newer),
			updated(team("clientco", "clientco-contractors", "github.com/shared/*"), older), personal())
		s.Teams[0].Policy.Repositories = []string{"github.com/acme/*"}
		expect(t, s, repo("github.com/shared/api"), Send, "clientco-contractors")
	})
	t.Run("GitLab subgroups match within a team", func(t *testing.T) {
		s := fixture(t, team("acme", "acme-platform", "gitlab.com/acme/platform/*"), personal())
		expect(t, s, repo("gitlab.com/acme/platform/api"), Send, "acme-platform")
		expect(t, s, repo("gitlab.com/acme/other"), Send, "personal")
	})
	t.Run("one normaliser for origins and entries", func(t *testing.T) {
		s := fixture(t, team("acme", "acme-platform", "GitHub.com/Acme/*"), personal())
		expect(t, s, repo("github.com/ACME/Api"), Send, "acme-platform")
	})
}

func TestUnknownAndOutsideGitGoToTheDefaultProject(t *testing.T) {
	t.Parallel()
	unknown, outside := Location{Kind: Unknown}, Location{Kind: OutsideGit}
	several := fixture(t)
	expect(t, several, unknown, Send, "personal")
	expect(t, several, outside, Send, "personal")
	expect(t, several, repo("github.com/nobody/lists-this"), Send, "personal")
	expect(t, several, Location{Kind: Unknown, Narrow: true}, Hold, "")
	if d := NewRouter(*several).Route(unknown, now); d.Reason != ReasonUnknownToPersonal {
		t.Fatalf("unknown location reason = %s, want %s", d.Reason, ReasonUnknownToPersonal)
	}

	defaultFirst := fixture(t, personal(), team("acme", "acme-platform", "github.com/acme/*"), team("clientco", "clientco-contractors", "github.com/clientco/app"))
	if !defaultFirst.Teams[len(defaultFirst.Teams)-1].Personal {
		t.Fatalf("the default project must stay last: %+v", defaultFirst.Teams)
	}
	expect(t, defaultFirst, unknown, Send, "personal")
	expect(t, defaultFirst, repo("github.com/acme/api"), Send, "acme-platform")

	alone := fixture(t, personal())
	expect(t, alone, unknown, Send, "personal")
	expect(t, alone, outside, Send, "personal")
}

func TestUnknownIsHeldWhenTheDefaultProjectIsUnavailable(t *testing.T) {
	t.Parallel()
	unknown, outside := Location{Kind: Unknown}, Location{Kind: OutsideGit}
	for name, block := range map[string]func(*Team){
		"expired":        func(t *Team) { t.Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour) },
		"sign_in_needed": func(t *Team) { t.SignInNeeded = true },
		"suspended":      func(t *Team) { t.Refusals = 1 },
		"refused":        func(t *Team) { t.Refusals = 2 },
	} {
		s := fixture(t)
		block(&s.Teams[len(s.Teams)-1])
		for _, loc := range []Location{unknown, outside} {
			d := NewRouter(*s).Route(loc, now)
			if d.Outcome != Hold || d.Reason != ReasonBlocked || d.EnrollmentID != s.Teams[len(s.Teams)-1].EnrollmentID {
				t.Errorf("%s/%s: %+v, want held for the default project", name, loc.Kind, d)
			}
		}
		expect(t, s, repo("github.com/acme/api"), Send, "acme-platform")
	}

	noDefault := fixture(t, team("acme", "acme-platform", "github.com/acme/*"), team("clientco", "clientco-contractors", "github.com/clientco/app"))
	expect(t, noDefault, unknown, Hold, "")
	expect(t, noDefault, outside, Hold, "")
	if !TakesUnplaced(*noDefault) {
		t.Fatal("a person's state with no default must hold unplaced records, not drop them")
	}

	listing := fixture(t, team("acme", "acme-platform", "github.com/acme/*"), personal("github.com/me/*"))
	expect(t, listing, unknown, Hold, "")
	expect(t, listing, outside, Hold, "")
	if UnknownToPersonal(*listing, now) {
		t.Fatal("a default project that lists repositories cannot take an unknown location")
	}
}

func TestOverlaps(t *testing.T) {
	t.Parallel()
	older, newer := now.Add(-48*time.Hour), now.Add(-time.Hour)
	s := fixture(t,
		updated(team("acme", "acme-platform", "github.com/shared/*", "github.com/acme/*"), older),
		updated(team("acme", "acme-mobile", "github.com/acme/api"), older),
		updated(team("clientco", "clientco-contractors", "github.com/shared/api", "github.com/clientco/*"), newer),
		personal("github.com/shared/*"))
	got := Overlaps(*s)
	if len(got) != 2 ||
		got[0].Entry != "github.com/acme/api" || got[0].Winner.TeamID != "acme-platform" || got[0].Other.TeamID != "acme-mobile" ||
		got[1].Entry != "github.com/shared/api" || got[1].Winner.TeamID != "clientco-contractors" || got[1].Other.TeamID != "acme-platform" {
		t.Fatalf("Overlaps = %+v", got)
	}
	for _, o := range got {
		expect(t, s, repo(o.Entry), Send, o.Winner.TeamID)
	}
}

func TestOverlapsNameOnlyTheRealWinner(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		updated(team("a", "a-team", "github.com/shared/api"), now.Add(-time.Hour)),
		updated(team("b", "b-team", "github.com/shared/api"), now.Add(-48*time.Hour)),
		updated(team("c", "c-team", "github.com/shared/api"), now.Add(-72*time.Hour)), personal())
	for _, o := range Overlaps(*s) {
		if o.Winner.TeamID != "a-team" {
			t.Errorf("Overlaps reports %s winning %s, but a-team collects it", o.Winner.TeamID, o.Entry)
		}
	}
	if n := len(Overlaps(*s)); n != 2 {
		t.Fatalf("Overlaps = %d, want a-team over b-team and over c-team", n)
	}
}

func TestOverlapsOnATieNameTheTeamTickedFirst(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		team("a", "a-team", "github.com/shared/api"),
		team("b", "b-team", "github.com/shared/api"),
		team("c", "c-team", "github.com/shared/api"), personal())
	got := Overlaps(*s)
	for _, o := range got {
		if o.Winner.TeamID != "a-team" {
			t.Errorf("Overlaps reports %s winning %s over %s, but a-team collects it", o.Winner.TeamID, o.Entry, o.Other.TeamID)
		}
	}
	if len(got) != 2 {
		t.Fatalf("Overlaps = %+v, want a-team over b-team and over c-team", got)
	}
	expect(t, s, repo("github.com/shared/api"), Send, "a-team")
}

func TestOverlapsListEachConflictOnce(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		updated(team("a", "a-team", "github.com/o/*", "github.com/o/x"), now.Add(-time.Hour)),
		updated(team("b", "b-team", "github.com/o/x"), now.Add(-48*time.Hour)), personal())
	if got := Overlaps(*s); len(got) != 1 || got[0].Entry != "github.com/o/x" || got[0].Winner.TeamID != "a-team" {
		t.Fatalf("Overlaps = %+v, want a-team over b-team on github.com/o/x once", got)
	}
}

func TestOrder(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		team("a", "undated"),
		updated(team("b", "old"), now.Add(-48*time.Hour)),
		updated(team("c", "new"), now.Add(-time.Hour)),
		updated(team("d", "old-too"), now.Add(-48*time.Hour)),
		updated(team("e", "refused"), now),
		personal())
	s.Teams[4].Refusals = 2
	var got []string
	for _, tm := range Order(*s) {
		got = append(got, tm.TeamID)
	}
	if want := []string{"new", "old", "old-too", "undated", "personal"}; !slices.Equal(got, want) {
		t.Fatalf("Order = %v, want %v", got, want)
	}
}

func TestRouteFollowsOrder(t *testing.T) {
	t.Parallel()
	old := now.Add(-48 * time.Hour)
	for name, teams := range map[string][]Team{
		"newest first":      {updated(team("a", "old", "github.com/x/*"), old), updated(team("b", "new", "github.com/x/*"), now)},
		"equal ages":        {updated(team("a", "first", "github.com/x/*"), old), updated(team("b", "second", "github.com/x/*"), old)},
		"undated last":      {team("a", "undated", "github.com/x/*"), updated(team("b", "dated", "github.com/x/*"), old)},
		"all undated":       {team("a", "u1", "github.com/x/*"), team("b", "u2", "github.com/x/*")},
		"refused passed by": {updated(team("a", "refused", "github.com/x/*"), now), updated(team("b", "kept", "github.com/x/*"), old)},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t, append(teams, personal())...)
			if name == "refused passed by" {
				s.Teams[0].Refusals = 2
			}
			first := Order(*s)[0]
			expect(t, s, repo("github.com/x/api"), Send, first.TeamID)
		})
	}
}

func TestOverlapsKeepAPartlyTakenConflict(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		updated(team("a", "mid", "github.com/x/*"), now.Add(-time.Hour)),
		updated(team("b", "old", "github.com/x/*"), now.Add(-48*time.Hour)),
		updated(team("c", "new", "github.com/x/one"), now),
		personal())
	o := Overlaps(*s)
	if !slices.ContainsFunc(o, func(v Overlap) bool {
		return v.Entry == "github.com/x/*" && v.Winner.TeamID == "mid" && v.Other.TeamID == "old"
	}) {
		t.Fatalf("Overlaps = %+v, want mid over old on github.com/x/*", o)
	}
}
