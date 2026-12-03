package routing

import (
	"errors"
	"reflect"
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
	t.TeamID, t.Policy.TeamID, t.Policy.Default, t.Policy.DefaultKnown = id, id, true, true
	return t
}

func releasedCLIDefault(id string) Team {
	t := namedDefault(id)
	t.Policy.Default, t.Policy.DefaultKnown = false, false
	return t
}

func TestDefaultIsTheOnePersonalTeamTheServerConfirmed(t *testing.T) {
	t.Parallel()
	confirmed := fixture(t, team("personal-p", "proj-a", "github.com/acme/a"), namedDefault("proj-x"))
	if d, ok := confirmed.Default(); !ok || d.TeamID != "proj-x" {
		t.Fatalf("Default() = %+v, %v; want proj-x", d, ok)
	}
	refreshedY := fixture(t, team("personal-p", "proj-y", "github.com/acme/y"), namedDefault("proj-x"))
	refreshedY.Teams[0].Policy.Default, refreshedY.Teams[0].Policy.DefaultKnown = true, true
	refused := fixture(t, namedDefault("proj-x"))
	refused.Teams[0].Refusals, refused.Teams[0].LastError = 2, Terminal
	for name, s := range map[string]*State{
		"a released-CLI Personal bit":                fixture(t, releasedCLIDefault("proj-x")),
		"another team's policy also says is_default": refreshedY,
		"a terminally refused default":               refused,
	} {
		if d, ok := s.Default(); ok {
			t.Errorf("%s: Default() = %+v, want none", name, d)
		}
		if d := NewRouter(*s).Route(Location{Kind: OutsideGit}, now); d.Outcome != Hold || d.EnrollmentID != "" {
			t.Errorf("%s: an outside-git record = %+v, want it held for no project", name, d)
		}
	}
}

func TestEnsureDefaultIsWriteOnce(t *testing.T) {
	t.Parallel()
	s := fixture(t, namedDefault("proj-x"))
	before := s.Teams[0]
	if _, _, err := s.EnsureDefault("personal-p", authURL, namedDefault("proj-y")); !errors.Is(err, ErrDefaultContradiction) {
		t.Fatalf("EnsureDefault naming another project over a confirmed default = %v, want a contradiction", err)
	}
	if len(s.Teams) != 1 || s.Teams[0].EnrollmentID != before.EnrollmentID || s.Teams[0].Epoch != before.Epoch {
		t.Fatalf("teams = %+v, want the confirmed default untouched", s.Teams)
	}
	if id, changed, err := s.EnsureDefault("personal-p", authURL, namedDefault("proj-x")); err != nil || changed || id != before.EnrollmentID {
		t.Fatalf("EnsureDefault of the confirmed default = %q, %v, %v; want a no-op", id, changed, err)
	}
	notDefault := namedDefault("proj-y")
	notDefault.Policy.Default = false
	empty := fixture(t, team("personal-p", "proj-a", "github.com/acme/a"))
	if _, _, err := empty.EnsureDefault("personal-p", authURL, notDefault); !errors.Is(err, ErrDefaultContradiction) {
		t.Fatalf("EnsureDefault with a policy that is not the default = %v, want a contradiction", err)
	}
}

func TestEnsureDefaultNeverWritesIsDefaultOverAStoredFalse(t *testing.T) {
	t.Parallel()
	stored := team("personal-p", "proj-x", "github.com/acme/x")
	stored.Policy.DefaultKnown = true
	s := fixture(t, stored, releasedCLIDefault("proj-r"))
	before := s.Teams[0]
	if _, _, err := s.EnsureDefault("personal-p", authURL, namedDefault("proj-x")); !errors.Is(err, ErrDefaultContradiction) {
		t.Fatalf("EnsureDefault promoting a project whose stored policy says it is not the default = %v, want a contradiction", err)
	}
	if s.Teams[0].Personal || s.Teams[0].Policy.Default || s.Teams[0].Epoch != before.Epoch {
		t.Fatalf("teams = %+v, want nothing written", s.Teams)
	}
}

func TestEnsureDefaultConfirmsOrPromotesAReleasedCLIStateInPlace(t *testing.T) {
	t.Parallel()
	same := fixture(t, team("personal-p", "proj-a", "github.com/acme/a"), releasedCLIDefault("proj-x"))
	xID := same.Teams[1].EnrollmentID
	if id, changed, err := same.EnsureDefault("personal-p", authURL, namedDefault("proj-x")); err != nil || !changed || id != xID {
		t.Fatalf("EnsureDefault confirming the released-CLI default = %q, %v, %v; want %s confirmed", id, changed, err, xID)
	}
	if d, ok := same.Default(); !ok || d.EnrollmentID != xID {
		t.Fatalf("Default() = %+v, %v; want proj-x under its enrollment", d, ok)
	}

	other := fixture(t, team("personal-p", "proj-d", "github.com/acme/d"), releasedCLIDefault("proj-x"))
	dID, staleID := other.Teams[0].EnrollmentID, other.Teams[1].EnrollmentID
	if id, _, err := other.EnsureDefault("personal-p", authURL, namedDefault("proj-d")); err != nil || id != dID {
		t.Fatalf("EnsureDefault promoting proj-d = %q, %v; want %s promoted in place", id, err, dID)
	}
	if other.Teams[0].EnrollmentID != staleID || other.Teams[0].Personal || other.Teams[0].Policy.Global() {
		t.Fatalf("teams = %+v, want proj-x kept under its enrollment as an ordinary project", other.Teams)
	}
	if d, ok := other.Default(); !ok || d.EnrollmentID != dID || !d.Policy.Global() {
		t.Fatalf("Default() = %+v, %v; want proj-d, global, under its own enrollment", d, ok)
	}
	if err := other.CheckSelection(); err != nil {
		t.Fatal(err)
	}
}

func TestPromotionNeverTakesAnOlderPolicyRevision(t *testing.T) {
	t.Parallel()
	selected := team("personal-p", "proj-y", "github.com/acme/y")
	selected.Policy.Revision, selected.Policy.IncludePrompts = 5, false
	s := fixture(t, selected, releasedCLIDefault("proj-x"))
	older := namedDefault("proj-y")
	older.Policy.Revision, older.Policy.IncludePrompts = 4, true
	if _, _, err := s.EnsureDefault("personal-p", authURL, older); err != nil {
		t.Fatal(err)
	}
	y := s.Teams[len(s.Teams)-1]
	if !y.Personal || y.TeamID != "proj-y" || y.Policy.Revision != 5 || y.Policy.IncludePrompts {
		t.Fatalf("promoted proj-y = %+v, want its stored revision 5 with prompts still excluded", y)
	}
}

func TestAPendingDefaultKeepsItsBacklogWaiting(t *testing.T) {
	t.Parallel()
	s := fixture(t, releasedCLIDefault("proj-x"))
	x := s.Teams[0]
	for _, loc := range []Location{{Kind: OutsideGit}, {Kind: Unknown}, repo("github.com/acme/unlisted")} {
		if v, d := NewRouter(*s).Recheck(Destination{EnrollmentID: x.EnrollmentID, Location: loc}, now); v != Wait {
			t.Errorf("%v queued for the released-CLI default before the repair = %s (%+v), want wait", loc, v, d)
		}
	}
	if _, _, err := s.EnsureDefault("personal-p", authURL, namedDefault("proj-x")); err != nil {
		t.Fatal(err)
	}
	if v, _ := NewRouter(*s).Recheck(Destination{EnrollmentID: x.EnrollmentID, Location: Location{Kind: OutsideGit}}, now); v != SendNow {
		t.Fatalf("after the repair the backlog = %s, want send", v)
	}
}

func TestARefusedConfirmedDefaultIsNeverDemotedForAnotherProject(t *testing.T) {
	t.Parallel()
	s := fixture(t, namedDefault("proj-x"))
	s.Teams[0].Refusals, s.Teams[0].LastError = 2, Terminal
	before := s.Teams[0]
	if err := s.DefaultConflict("proj-y", true, true); !errors.Is(err, ErrDefaultContradiction) {
		t.Fatalf("DefaultConflict naming proj-y over a refused confirmed proj-x = %v, want a conflict", err)
	}
	if _, _, err := s.EnsureDefault("personal-p", authURL, namedDefault("proj-y")); !errors.Is(err, ErrDefaultContradiction) {
		t.Fatalf("EnsureDefault of proj-y over a refused confirmed default = %v, want a refusal", err)
	}
	if len(s.Teams) != 1 || !reflect.DeepEqual(s.Teams[0], before) {
		t.Fatalf("teams = %+v, want nothing changed", s.Teams)
	}
	if v, d := NewRouter(*s).Recheck(Destination{EnrollmentID: before.EnrollmentID, Location: Location{Kind: OutsideGit}}, now); v != Wait {
		t.Fatalf("queued for the refused default = %s (%+v), want wait", v, d)
	}
}

func TestASuccessfulLookupOfTheSameDefaultClearsItsRefusal(t *testing.T) {
	t.Parallel()
	s := fixture(t, namedDefault("proj-x"))
	s.Teams[0].Refusals, s.Teams[0].LastError, s.Teams[0].RefusedAt = 2, OrgAccessLost, now
	id := s.Teams[0].EnrollmentID
	if _, ok := s.Default(); ok {
		t.Fatal("a refused default counts as the default")
	}
	if got, _, err := s.EnsureDefault("personal-p", authURL, namedDefault("proj-x")); err != nil || got != id {
		t.Fatalf("EnsureDefault of the same project = %q, %v", got, err)
	}
	if d, ok := s.Default(); !ok || d.EnrollmentID != id || d.Refusals != 0 || d.LastError != "" || !d.RefusedAt.IsZero() {
		t.Fatalf("Default() = %+v, %v; want proj-x back, unrefused, under its enrollment", d, ok)
	}
}

func TestAContradictingRefreshKeepsTheDefaultAndAppliesTheRest(t *testing.T) {
	t.Parallel()
	s := fixture(t, namedDefault("proj-x"))
	s.Teams[0].Policy.IncludePrompts = true
	x := s.Teams[0]
	contradicting := x.Policy
	contradicting.Revision, contradicting.IncludePrompts, contradicting.Default = x.Policy.Revision+1, false, false
	if _, err := s.ApplyRefresh(Refresh{EnrollmentID: x.EnrollmentID, Epoch: x.Epoch, Policy: &contradicting, At: now}); err != nil {
		t.Fatalf("a refresh whose default flag contradicts the confirmed default = %v, want it applied", err)
	}
	got := s.Teams[0]
	if !got.Policy.Default || got.Policy.IncludePrompts || got.Policy.Revision != contradicting.Revision {
		t.Fatalf("proj-x = %+v, want the default kept and the narrower content policy applied", got)
	}
	if d, ok := s.Default(); !ok || d.EnrollmentID != x.EnrollmentID {
		t.Fatalf("Default() = %+v, %v; want proj-x still the default", d, ok)
	}
	unreported := got.Policy
	unreported.Default, unreported.DefaultKnown, unreported.Revision = false, false, got.Policy.Revision+1
	if _, err := s.ApplyRefresh(Refresh{EnrollmentID: x.EnrollmentID, Epoch: got.Epoch, Policy: &unreported, At: now}); err != nil || !s.Teams[0].Policy.Default {
		t.Fatalf("a refresh that does not report is_default = %v, %+v; want the default kept", err, s.Teams[0])
	}
}

func TestASecondPositiveFlagIsIgnored(t *testing.T) {
	t.Parallel()
	s := fixture(t, team("personal-p", "proj-l", "github.com/acme/l"), namedDefault("proj-x"))
	l, x := s.Teams[0], s.Teams[1]
	saysDefault := l.Policy
	saysDefault.Default, saysDefault.DefaultKnown, saysDefault.Revision = true, true, l.Policy.Revision+1
	if _, err := s.ApplyRefresh(Refresh{EnrollmentID: l.EnrollmentID, Epoch: l.Epoch, Policy: &saysDefault, At: now}); err != nil {
		t.Fatalf("a second project reporting is_default = %v, want the refresh applied without its flag", err)
	}
	if s.Teams[0].Policy.Default || s.Teams[0].Policy.Revision != saysDefault.Revision {
		t.Fatalf("proj-l = %+v, want its policy applied and its default flag ignored", s.Teams[0])
	}
	if d, ok := s.Default(); !ok || d.EnrollmentID != x.EnrollmentID {
		t.Fatalf("Default() = %+v, %v; want proj-x still the default", d, ok)
	}
	if got := NewRouter(*s).Route(repo("github.com/acme/l"), now); got.Outcome != Send || got.EnrollmentID != l.EnrollmentID {
		t.Fatalf("a record for proj-l = %+v, want it sent to proj-l", got)
	}
	stored := team("personal-p", "proj-f", "github.com/acme/f")
	stored.Policy.DefaultKnown = true
	f := fixture(t, stored, releasedCLIDefault("proj-r"))
	flip := f.Teams[0].Policy
	flip.Default, flip.Revision = true, flip.Revision+1
	if _, err := f.ApplyRefresh(Refresh{EnrollmentID: f.Teams[0].EnrollmentID, Epoch: f.Teams[0].Epoch, Policy: &flip, At: now}); err != nil || f.Teams[0].Policy.Default {
		t.Fatalf("a refresh writing is_default over a stored false = %v, %+v; want the flag ignored", err, f.Teams[0])
	}
}
