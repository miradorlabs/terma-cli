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

func namedDefault(id string) Team {
	t := defaultIn("personal-p")
	t.TeamID, t.Policy.TeamID, t.Policy.Default = id, id, true
	return t
}

func TestEnsureDefaultCorrectsAStaleDefaultAndKeepsItsEnrollment(t *testing.T) {
	t.Parallel()
	stale := namedDefault("proj-x")
	stale.Policy.Default = false
	s := fixture(t, team("shared-s", "legacy-a", "github.com/acme/*"), stale)
	staleID := s.Teams[1].EnrollmentID
	if s.DefaultSettled() {
		t.Fatal("a default the server no longer marks as default counts as settled")
	}
	id, changed, err := s.EnsureDefault("personal-p", authURL, namedDefault("proj-y"))
	if err != nil || !changed || id == "" || id == staleID {
		t.Fatalf("EnsureDefault over a stale default = %q, %v, %v; want the server's default added", id, changed, err)
	}
	if len(s.Teams) != 3 || s.Teams[1].EnrollmentID != staleID || s.Teams[1].Personal || s.Teams[1].Policy.Global() {
		t.Fatalf("teams = %+v, want proj-x kept under its enrollment, no longer the default and no longer collecting everything", s.Teams)
	}
	if last := s.Teams[2]; !last.Personal || last.TeamID != "proj-y" || last.EnrollmentID != id {
		t.Fatalf("teams = %+v, want proj-y last as the default", s.Teams)
	}
	if err := s.CheckSelection(); err != nil || !s.DefaultSettled() {
		t.Fatalf("after the correction CheckSelection = %v, settled = %v", err, s.DefaultSettled())
	}

	promote := fixture(t, team("personal-p", "proj-y", "github.com/acme/y"), stale)
	yID := promote.Teams[0].EnrollmentID
	id, changed, err = promote.EnsureDefault("personal-p", authURL, namedDefault("proj-y"))
	if err != nil || !changed || id != yID {
		t.Fatalf("EnsureDefault when the server's default is already selected = %q, %v, %v; want %s promoted", id, changed, err, yID)
	}
	if len(promote.Teams) != 2 || promote.Teams[0].TeamID != "proj-x" || promote.Teams[0].Personal ||
		!promote.Teams[1].Personal || promote.Teams[1].EnrollmentID != yID || !promote.Teams[1].Policy.Global() {
		t.Fatalf("teams = %+v, want proj-x demoted and proj-y the default, last, with its fetched policy", promote.Teams)
	}
	if err := promote.CheckSelection(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureDefaultSettlesAfterTheServerMovesTheDefault(t *testing.T) {
	t.Parallel()
	s := fixture(t, namedDefault("proj-x"))
	if !s.DefaultSettled() {
		t.Fatal("a default the server marks as default is not settled")
	}
	if _, changed, err := s.EnsureDefault("personal-p", authURL, namedDefault("proj-y")); err != nil || !changed {
		t.Fatalf("EnsureDefault after the server moved the default = %v, %v", changed, err)
	}
	if s.Teams[0].Policy.Default || !s.DefaultSettled() {
		t.Fatalf("teams = %+v, want proj-x no longer marked as the default and the state settled", s.Teams)
	}
}

func TestEnsureDefaultConfirmsALegacyDefaultOnlyWithACurrentPolicy(t *testing.T) {
	t.Parallel()
	legacy := namedDefault("proj-y")
	legacy.Policy.Default, legacy.Policy.Revision = false, 3
	for name, tc := range map[string]struct {
		stored, fetched Team
		changed         bool
	}{
		"an older fetched revision": {legacy, namedDefault("proj-y"), false},
		"a newer fetched revision":  {legacy, func() Team { f := namedDefault("proj-y"); f.Policy.Revision = 4; return f }(), true},
		"already confirmed":         {namedDefault("proj-y"), namedDefault("proj-y"), false},
	} {
		s := fixture(t, tc.stored)
		epoch := s.Teams[0].Epoch
		id, changed, err := s.EnsureDefault("personal-p", authURL, tc.fetched)
		if err != nil || changed != tc.changed || id != s.Teams[0].EnrollmentID {
			t.Errorf("%s: EnsureDefault = %q, %v, %v; want changed=%v under the same enrollment", name, id, changed, err, tc.changed)
		}
		if tc.changed && (!s.DefaultSettled() || s.Teams[0].Epoch != epoch+1) {
			t.Errorf("%s: teams = %+v, want the fetched policy taken under a new epoch", name, s.Teams)
		}
	}
}

func TestPromotionNeverTakesAnOlderPolicyRevision(t *testing.T) {
	t.Parallel()
	selected := team("personal-p", "proj-y", "github.com/acme/y")
	selected.Policy.Revision, selected.Policy.IncludePrompts = 5, false
	s := fixture(t, selected, namedDefault("proj-x"))
	older := namedDefault("proj-y")
	older.Policy.Revision, older.Policy.IncludePrompts = 4, true
	if _, _, err := s.EnsureDefault("personal-p", authURL, older); err != nil {
		t.Fatal(err)
	}
	y := s.Teams[len(s.Teams)-1]
	if !y.Personal || y.TeamID != "proj-y" || y.Policy.Revision != 5 || y.Policy.IncludePrompts {
		t.Fatalf("promoted proj-y = %+v, want its stored revision 5 with prompts still excluded", y)
	}
	if _, ok := ConfirmedDefault(*s); ok || s.DefaultSettled() {
		t.Fatal("a default promoted without the server's current policy counts as confirmed; it must wait for a newer revision")
	}
}
