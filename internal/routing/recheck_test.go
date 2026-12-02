package routing

import (
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestRecheckNeverReroutes(t *testing.T) {
	t.Parallel()
	verdict := func(s *State, d Destination) Verdict {
		t.Helper()
		v, _ := NewRouter(*s).Recheck(d, now)
		return v
	}

	s := fixture(t)
	eAcme := enrollment(t, s, "acme-platform")
	d := Destination{EnrollmentID: eAcme, Location: repo("github.com/acme/api")}

	if got := verdict(s, d); got != SendNow {
		t.Fatalf("active matching team: %s, want send", got)
	}

	for name, block := range map[string]func(*State){
		"expired":        func(st *State) { st.Teams[0].Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour) },
		"sign_in_needed": func(st *State) { st.Teams[0].SignInNeeded = true },
		"suspended":      func(st *State) { st.Teams[0].Refusals = 1 },
	} {
		st := fixture(t)
		block(st)
		dCur := Destination{EnrollmentID: enrollment(t, st, "acme-platform"), Location: repo("github.com/acme/api")}
		if got := verdict(st, dCur); got != Wait {
			t.Errorf("%s: got %s, want wait", name, got)
		}
	}

	for name, change := range map[string]func(*State){
		"refused": func(st *State) {
			st.Teams[0].Refusals = 2
		},
		"deselected_and_personal_collects": func(st *State) {
			st.Deselect(enrollment(t, st, "acme-platform"))
		},
		"a_newer_policy_claims_it": func(st *State) {
			st.Teams[1].Policy.Repositories = []string{"github.com/acme/*"}
			st.Teams[1].Policy.UpdatedAt = now.Add(-time.Hour)
			st.Teams[0].Policy.UpdatedAt = now.Add(-48 * time.Hour)
		},
		"policy_dropped_repo": func(st *State) {
			st.Teams[0].Policy.Repositories = []string{"github.com/acme/other"}
		},
		"reselected_new_enrollment": func(st *State) {
			st.Deselect(enrollment(t, st, "acme-platform"))
			if _, err := st.Select(team("acme", "acme-platform", "github.com/acme/*")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		st := fixture(t)
		origID := enrollment(t, st, "acme-platform")
		change(st)
		if got := verdict(st, Destination{EnrollmentID: origID, Location: repo("github.com/acme/api")}); got != Discard {
			t.Errorf("%s: got %s, want drop", name, got)
		}
	}

	if got := verdict(s, Destination{EnrollmentID: "", Location: repo("github.com/acme/api")}); got != Discard {
		t.Fatalf("empty enrollment: %s, want drop", got)
	}
	if got := verdict(s, Destination{EnrollmentID: "never-selected", Location: repo("github.com/acme/api")}); got != Discard {
		t.Fatalf("unknown enrollment: %s, want drop", got)
	}
}

func TestRecheckPersonalUnknownAndOutsideGit(t *testing.T) {
	t.Parallel()
	onlyPersonal := func() (*State, string) {
		st := &State{Profile: "default", Account: testAccount}
		id, err := st.Select(personal())
		must(t, err)
		return st, id
	}
	for _, loc := range []Location{{Kind: Unknown}, {Kind: OutsideGit}} {
		st, ePers := onlyPersonal()
		d := Destination{EnrollmentID: ePers, Location: loc}
		if v, _ := NewRouter(*st).Recheck(d, now); v != SendNow {
			t.Fatalf("%s active personal: got %s, want send", loc.Kind, v)
		}
		for name, block := range map[string]func(*State){
			"expired":        func(s *State) { s.Teams[0].Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour) },
			"sign_in_needed": func(s *State) { s.Teams[0].SignInNeeded = true },
			"suspended":      func(s *State) { s.Teams[0].Refusals = 1 },
		} {
			s, id := onlyPersonal()
			block(s)
			if v, _ := NewRouter(*s).Recheck(Destination{EnrollmentID: id, Location: loc}, now); v != Wait {
				t.Errorf("%s/%s: got %s, want wait", loc.Kind, name, v)
			}
		}
		sRef, idRef := onlyPersonal()
		sRef.Teams[0].Refusals = 2
		if v, d := NewRouter(*sRef).Recheck(Destination{EnrollmentID: idRef, Location: loc}, now); v != Wait || d.EnrollmentID != "" {
			t.Errorf("%s/refused default: got %s (%+v), want wait for a default, with none chosen", loc.Kind, v, d)
		}
		sRef.Teams[0].Refusals = 0
		if v, _ := NewRouter(*sRef).Recheck(Destination{EnrollmentID: idRef, Location: loc}, now); v != SendNow {
			t.Errorf("%s/default recovered: got %s, want send", loc.Kind, v)
		}
	}
	s2, id2 := onlyPersonal()
	_, err := s2.Select(team("acme", "acme-platform", "github.com/acme/*"))
	must(t, err)
	if v, _ := NewRouter(*s2).Recheck(Destination{EnrollmentID: id2, Location: Location{Kind: Unknown}}, now); v != SendNow {
		t.Fatalf("unknown after second project ticked: got %s, want send to the default project", v)
	}
	s2.Teams[len(s2.Teams)-1].SignInNeeded = true
	for _, loc := range []Location{{Kind: Unknown}, {Kind: OutsideGit}} {
		if v, d := NewRouter(*s2).Recheck(Destination{EnrollmentID: id2, Location: loc}, now); v != Wait || d.EnrollmentID != id2 {
			t.Fatalf("%s with the default project blocked among several: got %s for %s, want wait for the default project", loc.Kind, v, d.EnrollmentID)
		}
	}
	other := enrollment(t, s2, "acme-platform")
	if v, _ := NewRouter(*s2).Recheck(Destination{EnrollmentID: other, Location: Location{Kind: Unknown}}, now); v != Discard {
		t.Fatalf("an unknown location queued for another project: got %s, want drop", v)
	}
	sNarrow, idNarrow := onlyPersonal()
	sNarrow.Teams[0].SignInNeeded = true
	if v, _ := NewRouter(*sNarrow).Recheck(Destination{EnrollmentID: idNarrow, Location: Location{Kind: Unknown, Narrow: true}}, now); v != Discard {
		t.Fatalf("narrow unknown on blocked personal: got %s, want drop", v)
	}
}
