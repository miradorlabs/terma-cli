package routing

import (
	"errors"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func defaultIn(org string) Team {
	t := personal()
	t.OrganizationID, t.Policy.OrganizationID = org, org
	return t
}

func TestEnsureDefaultAppendsToALegacySharedOnlyState(t *testing.T) {
	t.Parallel()
	s := fixture(t, team("shared-s", "legacy-a", "github.com/acme/*"), team("shared-s", "legacy-b", "github.com/acme/b"))
	before := []Team{s.Teams[0], s.Teams[1]}
	id, added, err := s.EnsureDefault("personal-p", authURL, defaultIn("personal-p"))
	if err != nil || !added || id == "" {
		t.Fatalf("EnsureDefault on a legacy shared-only state = %q, %v, %v; want the default appended", id, added, err)
	}
	if len(s.Teams) != 3 || !s.Teams[2].Personal || s.Teams[2].EnrollmentID != id {
		t.Fatalf("teams = %+v, want the default last", s.Teams)
	}
	for i, b := range before {
		if s.Teams[i].EnrollmentID != b.EnrollmentID || s.Teams[i].Epoch != b.Epoch {
			t.Fatalf("EnsureDefault re-enrolled %s", b.TeamID)
		}
	}
	if again, added, err := s.EnsureDefault("personal-p", authURL, defaultIn("personal-p")); err != nil || added || again != id {
		t.Fatalf("second EnsureDefault = %q, %v, %v; want a no-op", again, added, err)
	}
	if err := s.CheckSelection(); err != nil {
		t.Fatalf("CheckSelection after EnsureDefault: %v", err)
	}
}

func TestEnsureDefaultRefuses(t *testing.T) {
	t.Parallel()
	other := team("shared-s", "legacy-a", "github.com/acme/*")
	other.AuthURL, other.Policy.AuthURL = "https://auth.staging.example", "https://auth.staging.example"
	for name, tc := range map[string]struct {
		state       *State
		org, auth   string
		candidateFn func() Team
	}{
		"not personal":                  {fixture(t, team("a", "x")), "personal-p", authURL, func() Team { return team("personal-p", "d") }},
		"not in the personal workspace": {fixture(t, team("a", "x")), "personal-p", authURL, func() Team { return defaultIn("shared-s") }},
		"another environment":           {fixture(t, team("a", "x")), "personal-p", "https://auth.other", func() Team { return defaultIn("personal-p") }},
		"a team in another environment": {fixture(t, other), "personal-p", authURL, func() Team { return defaultIn("personal-p") }},
		"a different default already":   {fixture(t, defaultIn("personal-q")), "personal-p", authURL, func() Team { return defaultIn("personal-p") }},
	} {
		before := len(tc.state.Teams)
		if _, _, err := tc.state.EnsureDefault(tc.org, tc.auth, tc.candidateFn()); err == nil || len(tc.state.Teams) != before {
			t.Errorf("%s: EnsureDefault = %v with %d teams, want a refusal that changes nothing", name, err, len(tc.state.Teams))
		}
	}
	srv := fixture(t, team("a", "x"))
	srv.Account = sendas.NoPersonLane
	if _, _, err := srv.EnsureDefault("personal-p", authURL, defaultIn("personal-p")); err == nil {
		t.Error("EnsureDefault added a default to a server key's state")
	}
}

func TestSelectionWritersRequireTheDefault(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := CreateSelection(dir, "default", testAccount, func(s *State) error {
		_, err := s.Select(team("shared-s", "legacy-a", "github.com/acme/*"))
		return err
	}); !errors.Is(err, ErrNoDefault) {
		t.Fatalf("CreateSelection without a default = %v, want ErrNoDefault", err)
	}
	st, err := Create(dir, "default", testAccount, func(s *State) error {
		_, err := s.Select(team("shared-s", "legacy-a", "github.com/acme/*"))
		return err
	})
	must(t, err)
	if _, err := Update(dir, "default", st.Expect(), func(s *State) error { s.Teams[0].LastError = Transient; return nil }); err != nil {
		t.Fatalf("a refresh write of a state with no default: %v", err)
	}
	st, _, err = Load(dir, "default")
	must(t, err)
	if _, err := UpdateSelection(dir, "default", st.Expect(), func(s *State) error {
		s.Deselect(s.Teams[0].EnrollmentID)
		return nil
	}); !errors.Is(err, ErrNoDefault) {
		t.Fatalf("UpdateSelection leaving no default = %v, want ErrNoDefault", err)
	}
	if _, err := UpdateSelection(dir, "default", st.Expect(), func(s *State) error {
		_, _, err := s.EnsureDefault("personal-p", authURL, defaultIn("personal-p"))
		return err
	}); err != nil {
		t.Fatalf("UpdateSelection adding the default: %v", err)
	}
	if _, err := CreateSelection(dir, "srv", sendas.NoPersonLane, func(s *State) error {
		_, err := s.Select(team("a", "x"))
		return err
	}); err != nil {
		t.Fatalf("a server key's selection needs no default: %v", err)
	}
}
