package routing

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func propProjectPolicy(rng *rand.Rand, org, projID, auth string, personal bool, base time.Time, rev int64) config.Policy {
	owners := []string{"github.com/acme", "github.com/beta", "gitlab.com/gamma", "github.com/acme-other"}
	repos := []string{"api", "web", "cli", "sub/service"}
	pol := config.Policy{
		Mode:           config.ModeRepo,
		ProjectID:      projID,
		OrganizationID: org,
		AuthURL:        auth,
		Wildcards:      rng.IntN(4) != 0,
		Revision:       rev,
		FetchedAt:      base.Add(-time.Duration(rng.IntN(10)) * 24 * time.Hour),
		Unset:          rng.IntN(8) == 0,
	}
	if personal && rng.IntN(2) == 0 {
		pol.Mode = config.ModeGlobal
		return pol
	}
	n := rng.IntN(4)
	for range n {
		own := owners[rng.IntN(len(owners))]
		switch rng.IntN(4) {
		case 0:
			pol.Repositories = append(pol.Repositories, own+"/*")
		case 1:
			pol.Repositories = append(pol.Repositories, own+"/"+repos[rng.IntN(len(repos))])
		case 2:
			pol.Repositories = append(pol.Repositories, "https://"+own+"/"+repos[rng.IntN(len(repos))]+".git")
		default:
			pol.Repositories = append(pol.Repositories, own+"/sub/*")
		}
	}
	return pol
}

func propLocations() []Location {
	return []Location{
		{Kind: OutsideGit},
		{Kind: Unknown, Narrow: false},
		{Kind: Unknown, Narrow: true},
		{Kind: Repository, Repository: "github.com/acme/api"},
		{Kind: Repository, Repository: "https://GitHub.com/Acme/Api.git"},
		{Kind: Repository, Repository: "git@github.com:acme/sub/service.git"},
		{Kind: Repository, Repository: "github.com/acme-other/api"},
		{Kind: Repository, Repository: "github.com/beta/web"},
		{Kind: Repository, Repository: "gitlab.com/gamma/cli"},
		{Kind: Repository, Repository: "github.com/unlisted/repo"},
		{Kind: Repository, Repository: "github.com/acme/../beta/api"},
		{Kind: Repository, Repository: "github.com/acme"},
		{Kind: Repository, Repository: ""},
	}
}

func assertRouteAndRecheckInvariants(t *testing.T, s *State, knownIDs []string, timestamps []time.Time) {
	t.Helper()
	if err := s.check(); err != nil {
		t.Fatalf("State.check() failed: %v", err)
	}
	router := NewRouter(*s)
	locs := propLocations()
	checkIDs := append(slices.Clone(knownIDs), "", "nonexistent-enrollment")
	for _, p := range s.Projects {
		if !slices.Contains(checkIDs, p.EnrollmentID) {
			checkIDs = append(checkIDs, p.EnrollmentID)
		}
	}

	for _, ts := range timestamps {
		for _, loc := range locs {
			dec := router.Route(loc, ts)
			if dec.Outcome == Send {
				if dec.EnrollmentID == "" {
					t.Fatalf("Route(%+v) returned Send with empty EnrollmentID", loc)
				}
				proj, ok := s.Project(dec.EnrollmentID)
				if !ok {
					t.Fatalf("Route(%+v) returned Send for unknown enrollment %q", loc, dec.EnrollmentID)
				}
				if st := proj.StateAt(ts); st != Active {
					t.Fatalf("Route(%+v) returned Send for project %s in state %s", loc, proj.ProjectID, st)
				}
			}
			if dec.Outcome == Hold && dec.Reason == ReasonBlocked {
				proj, ok := s.Project(dec.EnrollmentID)
				if !ok {
					t.Fatalf("Route(%+v) returned Blocked Hold for unknown enrollment %q", loc, dec.EnrollmentID)
				}
				if st := proj.StateAt(ts); st == Active || st != dec.Blocked {
					t.Fatalf("Route(%+v) blocked=%s, project StateAt=%s", loc, dec.Blocked, st)
				}
			}
			for _, id := range checkIDs {
				verdict, rdec := router.Recheck(Destination{EnrollmentID: id, Location: loc}, ts)
				wantSend := dec.Outcome == Send && dec.EnrollmentID == id
				if (verdict == SendNow) != wantSend {
					t.Fatalf("Recheck(id=%q, loc=%+v)=%s (rdec=%+v), Route=%+v", id, loc, verdict, rdec, dec)
				}
				if proj, ok := s.Project(id); ok && proj.StateAt(ts) == Refused && verdict != Discard {
					t.Fatalf("Recheck on Refused project %s returned %s, want Discard", id, verdict)
				}
				if verdict == SendNow && (rdec.Outcome != Send || rdec.EnrollmentID != id) {
					t.Fatalf("Recheck SendNow had mismatched decision %+v for id=%q", rdec, id)
				}
			}
		}
	}
}

func TestRoutingStateMachineAndRouteRecheckProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x524f5554, 0xabcdef0123456789))
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	orgs := []string{"org-acme", "org-beta", "org-gamma"}
	auths := []string{authURL, "https://auth2.example"}
	timestamps := []time.Time{
		base,
		base.Add(3 * 24 * time.Hour),
		base.Add(config.MaxPolicyAge + time.Hour),
	}

	for scenario := range 100 {
		s := &State{Profile: "default", Account: testAccount}
		var knownIDs []string
		nextProj := 0

		for step := range 30 {
			switch rng.IntN(6) {
			case 0, 1:
				nextProj++
				personalProj := rng.IntN(4) == 0
				org := orgs[rng.IntN(len(orgs))]
				auth := auths[rng.IntN(len(auths))]
				projID := fmt.Sprintf("proj-%d-%d", scenario, nextProj)
				if len(s.Projects) > 0 && rng.IntN(6) == 0 {
					projID = s.Projects[rng.IntN(len(s.Projects))].ProjectID
				}
				pol := propProjectPolicy(rng, org, projID, auth, personalProj, base, 1)
				if rng.IntN(10) == 0 {
					pol.Mode = config.ModeGlobal
					personalProj = false
				}
				if rng.IntN(10) == 0 {
					pol.FetchedAt = time.Time{}
				}
				if rng.IntN(10) == 0 {
					pol.OrganizationID = "wrong-org"
				}
				id, err := s.Select(Project{
					OrganizationID: org,
					AuthURL:        auth,
					ProjectID:      projID,
					Personal:       personalProj,
					Policy:         pol,
				})
				if err == nil {
					knownIDs = append(knownIDs, id)
				}
			case 2:
				target := "missing-id"
				if len(s.Projects) > 0 && rng.IntN(5) != 0 {
					target = s.Projects[rng.IntN(len(s.Projects))].EnrollmentID
				}
				s.Deselect(target)
			case 3, 4:
				if len(s.Projects) == 0 {
					continue
				}
				p := s.Projects[rng.IntN(len(s.Projects))]
				epoch := p.Epoch
				if rng.IntN(5) == 0 {
					epoch++
				}
				ref := Refresh{EnrollmentID: p.EnrollmentID, Epoch: epoch, At: base.Add(time.Duration(step) * time.Minute)}
				switch rng.IntN(7) {
				case 0:
					pol := propProjectPolicy(rng, p.OrganizationID, p.ProjectID, p.AuthURL, p.Personal, base, p.Policy.Revision+int64(rng.IntN(3)))
					if rng.IntN(4) == 0 {
						pol.Mode = config.ModeGlobal
					}
					ref.Policy = &pol
				case 1:
					pol := propProjectPolicy(rng, "other-org", p.ProjectID, p.AuthURL, p.Personal, base, p.Policy.Revision+1)
					ref.Policy = &pol
				case 2:
					pol := propProjectPolicy(rng, p.OrganizationID, p.ProjectID, p.AuthURL, p.Personal, base, p.Policy.Revision-1)
					ref.Policy = &pol
				case 3:
					ref.Failure = Terminal
				case 4:
					ref.Failure = OrgAccessLost
				case 5:
					ref.Failure = SignIn
				case 6:
					ref.Failure = Transient
				}
				_, _ = s.ApplyRefresh(ref)
			case 5:
				if len(s.Projects) == 0 {
					continue
				}
				p := s.Projects[rng.IntN(len(s.Projects))]
				epochs := map[string]int64{}
				for _, cand := range s.Projects {
					if rng.IntN(2) == 0 {
						epochs[cand.EnrollmentID] = cand.Epoch
					} else {
						epochs[cand.EnrollmentID] = cand.Epoch + 1
					}
				}
				s.ApplyOrgAccessLost(p.OrganizationID, p.AuthURL, epochs, base.Add(time.Duration(step)*time.Minute))
			}
			assertRouteAndRecheckInvariants(t, s, knownIDs, timestamps)
		}
	}
}

func propHasDotSegment(raw string) bool {
	s := strings.TrimSpace(raw)
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	}
	for seg := range strings.SplitSeq(s, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func TestParseEntryWildcardSoundnessProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x454e5452, 0x1122334455667788))
	hosts := []string{"github.com", "gitlab.com", "git.example.com", "github.com.evil"}
	owners := []string{"acme", "acme-evil", "acme2", "org"}
	names := []string{"app", "web", "sub/app", "a/b/c"}

	for range 300 {
		h := hosts[rng.IntN(len(hosts))]
		o := owners[rng.IntN(len(owners))]
		raw := h + "/" + o + "/*"
		if rng.IntN(3) == 0 {
			raw = "https://" + raw
		}
		e, ok := ParseEntry(raw, true)
		if !ok || !e.Wildcard() {
			t.Fatalf("ParseEntry(%q, true) = (%+v, %v), want wildcard", raw, e, ok)
		}
		if !config.IsOwnerKey(e.Key()) || e.Key() != h+"/"+o {
			t.Fatalf("wildcard key = %q, want %q", e.Key(), h+"/"+o)
		}
		if e.Matches(h + "/" + o) {
			t.Fatalf("wildcard %q matched bare owner %q", raw, h+"/"+o)
		}
		for _, h2 := range hosts {
			for _, o2 := range owners {
				for _, n := range names {
					cand := h2 + "/" + o2 + "/" + n
					want := h2 == h && o2 == o
					if got := e.Matches(cand); got != want {
						t.Fatalf("entry %q Matches(%q) = %v, want %v", raw, cand, got, want)
					}
				}
			}
		}
		if eNoWild, ok := ParseEntry(raw, false); ok && eNoWild.Matches(h+"/"+o+"/app") {
			t.Fatalf("wildcards=false entry %q matched %s/%s/app", raw, h, o)
		}
	}

	reinterpreted := []string{
		"github.com/acme//repo",
		"https://github.com/acme//repo",
		"github.com/acme/repo?tab=1",
		"github.com/acme/repo#frag",
		"github.com/acme/repo%20name",
		"github.com/acme/../other/*",
		"github.com/acme/./repo",
		"github.com/acme/..",
		"github.com/*",
		"github.com/*/*",
		"github.com/acme/*/*",
		"github.com/acme/a*b",
	}
	for _, bad := range reinterpreted {
		if e, ok := ParseEntry(bad, true); ok {
			t.Fatalf("ParseEntry(%q, true) unexpectedly accepted as %+v", bad, e)
		}
	}
}

func FuzzParseEntryAndMatches(f *testing.F) {
	f.Add("github.com/acme/*", "github.com/acme/api", true)
	f.Add("github.com/acme/*", "github.com/acme-evil/api", true)
	f.Add("github.com/acme/sub/*", "github.com/acme/sub/deep/repo", true)
	f.Add("https://github.com/acme//api", "github.com/acme/api", true)
	f.Add("github.com/acme/repo?x=1", "github.com/acme/repo", true)
	f.Add("github.com/acme/../beta/*", "github.com/beta/api", true)
	f.Add("git@github.com:acme/api.git", "https://GitHub.com/Acme/Api.git", true)
	f.Add("ssh://git@[2001:db8::1]:2222/org/repo", "https://[2001:db8::1]/org/repo.git", true)
	f.Add("github.com/acme/*/*", "github.com/acme/a/b", true)
	f.Add("github.com/acme/*", "github.com/acme/api", false)

	f.Fuzz(func(t *testing.T, rawEntry, rawRepo string, wildcards bool) {
		e, ok := ParseEntry(rawEntry, wildcards)
		if config.Reinterpreted(rawEntry) && ok {
			t.Fatalf("ParseEntry(%q, %v) accepted reinterpreted entry", rawEntry, wildcards)
		}
		if propHasDotSegment(rawEntry) && ok {
			t.Fatalf("ParseEntry(%q, %v) accepted dot segment", rawEntry, wildcards)
		}
		if !ok {
			return
		}
		matched := e.Matches(rawRepo)
		if !wildcards && strings.Contains(rawEntry, "*") && matched {
			t.Fatalf("wildcards=false entry %q matched %q", rawEntry, rawRepo)
		}
		if !matched {
			return
		}
		normRepo := Normalize(rawRepo)
		if !config.IsRepositoryKey(normRepo) {
			t.Fatalf("entry %q matched non-repository key %q (%q)", rawEntry, rawRepo, normRepo)
		}
		if e.Wildcard() {
			if !config.IsOwnerKey(e.Key()) {
				t.Fatalf("wildcard entry %q has non-owner key %q", rawEntry, e.Key())
			}
			if Owner(normRepo) != e.Key() {
				t.Fatalf("wildcard entry %q (owner %q) crossed boundary to match %q (owner %q)", rawEntry, e.Key(), normRepo, Owner(normRepo))
			}
			if e.Matches("evil." + normRepo) {
				t.Fatalf("wildcard entry %q crossed host boundary for evil.%s", rawEntry, normRepo)
			}
			parts := strings.Split(normRepo, "/")
			if len(parts) <= e.Fixed() {
				t.Fatalf("wildcard entry %q (fixed=%d) matched too-shallow repo %q", rawEntry, e.Fixed(), normRepo)
			}
			mutOwner := parts[0] + "/" + parts[1] + "-other/" + strings.Join(parts[2:], "/")
			if e.Matches(mutOwner) {
				t.Fatalf("wildcard entry %q crossed owner boundary to %q", rawEntry, mutOwner)
			}
		} else if normRepo != e.Key() {
			t.Fatalf("exact entry %q (key %q) matched %q", rawEntry, e.Key(), normRepo)
		}
	})
}
