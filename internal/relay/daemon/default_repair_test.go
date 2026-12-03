package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const personalOrgID = "org-personal"

func repairRig(t *testing.T, teams ...routing.Team) (*config.Config, routing.State, string) {
	t.Helper()
	stateDir, cfgDir := t.TempDir(), t.TempDir()
	alice := testAccount("alice")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})
	st := writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Teams: teams})
	return &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, Account: alice}, st, alice
}

func fetchedDefault(now time.Time) routing.Team {
	return activeTeam("", "team-default", personalOrgID, true, now)
}

func TestRepairDefaultAppendsTheAccountsDefaultToALegacySharedState(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	legacy := activeTeam("e-legacy", "team-legacy", "org-shared", false, now, "github.com/acme/*")
	cfg, before, alice := repairRig(t, legacy)
	var asked []string
	d := Deps{
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(_ context.Context, _ *config.Config, account string) (routing.Team, error) {
			asked = append(asked, account)
			return fetchedDefault(now), nil
		},
	}
	id, err := d.RepairDefault(t.Context(), cfg)
	if err != nil || id == "" {
		t.Fatalf("RepairDefault = %q, %v", id, err)
	}
	st, _, err := routing.Load(cfg.StateDir, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Teams) != 2 || st.Teams[0].EnrollmentID != "e-legacy" || !st.Teams[1].Personal || st.Teams[1].EnrollmentID != id || st.Generation != before.Generation+1 {
		t.Fatalf("repaired state = %+v, want the legacy enrollment kept and the default appended last", st)
	}
	if len(asked) != 1 || asked[0] != alice {
		t.Fatalf("the default was looked up for %v, want once for the state's account", asked)
	}
	if again, err := d.RepairDefault(t.Context(), cfg); err != nil || again != "" {
		t.Fatalf("a second RepairDefault = %q, %v; want nothing to do", again, err)
	}
}

func TestRepairDefaultIsBoundToTheLiveSignIn(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	t.Run("another account is signed in", func(t *testing.T) {
		t.Parallel()
		cfg, before, _ := repairRig(t)
		d := Deps{
			LiveAccount: func(*config.Config) string { return testAccount("bob") },
			DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) {
				t.Fatal("the default was looked up for a state of another account")
				return routing.Team{}, nil
			},
		}
		if _, err := d.RepairDefault(t.Context(), cfg); !errors.Is(err, routing.ErrAccountMismatch) {
			t.Fatalf("RepairDefault = %v, want ErrAccountMismatch", err)
		}
		if st, _, _ := routing.Load(cfg.StateDir, "default"); st.Generation != before.Generation || len(st.Teams) != 0 {
			t.Fatalf("state changed: %+v", st)
		}
	})
	t.Run("the sign-in changes between the lookup and the write", func(t *testing.T) {
		t.Parallel()
		cfg, before, alice := repairRig(t)
		var live atomic.Value
		live.Store(alice)
		d := Deps{
			LiveAccount: func(*config.Config) string { return live.Load().(string) },
			DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) {
				live.Store(testAccount("bob"))
				return fetchedDefault(now), nil
			},
		}
		if _, err := d.RepairDefault(t.Context(), cfg); !errors.Is(err, routing.ErrAccountMismatch) {
			t.Fatalf("RepairDefault = %v, want ErrAccountMismatch", err)
		}
		if st, _, _ := routing.Load(cfg.StateDir, "default"); st.Generation != before.Generation || len(st.Teams) != 0 {
			t.Fatalf("a default fetched before the sign-in changed was written: %+v", st)
		}
	})
	t.Run("the lookup fails", func(t *testing.T) {
		t.Parallel()
		cfg, before, alice := repairRig(t)
		d := Deps{
			LiveAccount: func(*config.Config) string { return alice },
			DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) {
				return routing.Team{}, errors.New("offline")
			},
		}
		if _, err := d.RepairDefault(t.Context(), cfg); err == nil {
			t.Fatal("RepairDefault succeeded offline")
		}
		if st, _, _ := routing.Load(cfg.StateDir, "default"); st.Generation != before.Generation {
			t.Fatalf("state changed offline: %+v", st)
		}
	})
}

func TestRepairDefaultGivesUpOnAConflictAndLooksUpAgainNextTime(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	legacy := activeTeam("e-legacy", "team-legacy", "org-shared", false, now, "github.com/acme/*")
	cfg, _, alice := repairRig(t, legacy)
	var bumps, lookups atomic.Int32
	d := Deps{
		LiveAccount: func(*config.Config) string {
			if bumps.Add(1) == 1 {
				if _, err := routing.Update(cfg.StateDir, "default", routing.Expect{Account: alice}, func(s *routing.State) error {
					s.Teams[0].LastError = routing.Transient
					return nil
				}); err != nil {
					t.Errorf("concurrent refresh: %v", err)
				}
			}
			return alice
		},
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) {
			lookups.Add(1)
			return fetchedDefault(now), nil
		},
	}
	if id, err := d.RepairDefault(t.Context(), cfg); !errors.Is(err, routing.ErrStaleGeneration) || id != "" {
		t.Fatalf("RepairDefault losing its compare-and-set = %q, %v; want it to give up", id, err)
	}
	if st, _, _ := routing.Load(cfg.StateDir, "default"); len(st.Teams) != 1 {
		t.Fatalf("state = %+v, want only the concurrent refresh", st)
	}
	id, err := d.RepairDefault(t.Context(), cfg)
	if err != nil || id == "" || lookups.Load() != 2 {
		t.Fatalf("the next RepairDefault = %q, %v after %d lookups; want it to look the default up again and add it", id, err, lookups.Load())
	}
}

func TestRepairDefaultWritesNothingWhenTheServerContradictsAConfirmedDefault(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	cfg, before, alice := repairRig(t, activeTeam("e-def", "team-default", personalOrgID, true, now))
	other := fetchedDefault(now)
	other.TeamID, other.Policy.TeamID = "team-other", "team-other"
	d := Deps{
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return other, nil },
	}
	if id, err := d.RepairDefault(t.Context(), cfg); id != "" || err != nil {
		t.Fatalf("RepairDefault with a confirmed default = %q, %v; want nothing to do", id, err)
	}
	st, _, _ := routing.Load(cfg.StateDir, "default")
	if st.Generation != before.Generation {
		t.Fatalf("state = %+v, want nothing written", st)
	}
}

func TestRepairDefaultNeverRecreatesATornDownState(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	cfg, st, alice := repairRig(t)
	d := Deps{
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) {
			if err := routing.Delete(cfg.StateDir, "default", st.Expect()); err != nil {
				t.Errorf("teardown: %v", err)
			}
			return fetchedDefault(now), nil
		},
	}
	if id, err := d.RepairDefault(t.Context(), cfg); id != "" || err != nil && !errors.Is(err, routing.ErrNoState) {
		t.Fatalf("RepairDefault after teardown = %q, %v", id, err)
	}
	if _, found, _ := routing.Load(cfg.StateDir, "default"); found {
		t.Fatal("the repair recreated a torn-down routing state")
	}
}

func TestRepairDefaultsRepairsAnEmptyStateWithoutAnyEnrollment(t *testing.T) {
	now := time.Now().UTC()
	cfg, _, alice := repairRig(t)
	t.Parallel()
	changed := make(chan []string, 4)
	d := Deps{
		RepairEvery: 50 * time.Millisecond, RepairDiscover: 20 * time.Millisecond,
		LoadConfig:  func() (*config.Config, error) { return cfg, nil },
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return fetchedDefault(now), nil },
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go d.RepairDefaults(ctx, func(ids ...string) { changed <- ids })
	select {
	case ids := <-changed:
		st, _, _ := routing.Load(cfg.StateDir, "default")
		if _, ok := st.Default(); len(st.Teams) != 1 || !ok || len(ids) != 0 {
			t.Fatalf("state = %+v after a change of %v; want the default added and every project rechecked", st, ids)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an empty person-lane state was never repaired")
	}
}

func TestRepairDefaultsCorrectsADefaultTheReleasedCLIDerivedFromTheWorkspaceType(t *testing.T) {
	now := time.Now().UTC()
	marked := activeTeam("e-x", "team-x", personalOrgID, true, now)
	marked.Policy.Default, marked.Policy.DefaultKnown = false, false
	cfg, before, alice := repairRig(t, marked)
	t.Parallel()
	changed := make(chan []string, 4)
	d := Deps{
		RepairEvery: 50 * time.Millisecond, RepairDiscover: 20 * time.Millisecond,
		LoadConfig:  func() (*config.Config, error) { return cfg, nil },
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return fetchedDefault(now), nil },
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go d.RepairDefaults(ctx, func(ids ...string) { changed <- ids })
	select {
	case ids := <-changed:
		st, _, _ := routing.Load(cfg.StateDir, "default")
		if len(st.Teams) != 2 || st.Teams[0].EnrollmentID != "e-x" || st.Teams[0].Personal || st.Teams[0].Policy.Global() ||
			!st.Teams[1].Personal || st.Teams[1].TeamID != "team-default" || st.StateID != before.StateID {
			t.Fatalf("state = %+v, want team-x kept under e-x as an ordinary project and team-default appended as the default", st)
		}
		if len(ids) != 0 {
			t.Fatalf("changed enrollments = %v, want every project rechecked", ids)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a default the server does not mark as default was never corrected")
	}
}

func TestRepairDefaultConfirmsAReleasedCLIDefaultOnlyFromItsPolicy(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	unverified := activeTeam("e-def", "team-default", personalOrgID, true, now)
	unverified.Policy.Default, unverified.Policy.DefaultKnown = false, false
	cfg, before, alice := repairRig(t, unverified)
	listOnly := fetchedDefault(now)
	listOnly.Policy.Default = false
	lookup := listOnly
	d := Deps{
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return lookup, nil },
	}
	if _, err := d.RepairDefault(t.Context(), cfg); !errors.Is(err, routing.ErrDefaultContradiction) {
		t.Fatalf("RepairDefault with a policy that does not say is_default = %v, want a contradiction", err)
	}
	if st, _, _ := routing.Load(cfg.StateDir, "default"); st.Teams[0].Contradicted == "" || st.Teams[0].Policy.Default || st.ConsentGeneration != before.ConsentGeneration {
		t.Fatalf("state = %+v, want only the blocked mark written", st)
	}
	lookup = fetchedDefault(now)
	if id, err := d.RepairDefault(t.Context(), cfg); id != "e-def" || err != nil {
		t.Fatalf("RepairDefault with the server's policy = %q, %v; want e-def confirmed in place", id, err)
	}
	st, _, _ := routing.Load(cfg.StateDir, "default")
	if def, ok := st.Default(); !ok || def.EnrollmentID != "e-def" || st.ConsentGeneration != before.ConsentGeneration {
		t.Fatalf("state = %+v, want e-def confirmed with no consent change", st)
	}
	if id, err := d.RepairDefault(t.Context(), cfg); id != "" || err != nil {
		t.Fatalf("a second RepairDefault = %q, %v; want nothing to do", id, err)
	}
}

func TestRepairNamingAnotherProjectOverARefusedConfirmedDefaultOnlyMarksIt(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	gone := activeTeam("e-def", "team-default", personalOrgID, true, now)
	gone.Refusals, gone.LastError = 2, routing.OrgAccessLost
	cfg, before, alice := repairRig(t, gone)
	other := fetchedDefault(now)
	other.TeamID, other.Policy.TeamID = "team-other", "team-other"
	d := Deps{
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return other, nil },
	}
	if _, err := d.RepairDefault(t.Context(), cfg); !errors.Is(err, routing.ErrDefaultContradiction) {
		t.Fatalf("RepairDefault naming another project = %v, want a contradiction", err)
	}
	st, _, _ := routing.Load(cfg.StateDir, "default")
	got := st.Teams[0]
	if len(st.Teams) != 1 || got.Contradicted == "" || !got.Personal || got.Refusals != 2 || got.Epoch != before.Teams[0].Epoch || st.ConsentGeneration != before.ConsentGeneration {
		t.Fatalf("state = %+v, want only the blocked mark", st.Teams)
	}
	v, _ := routing.NewRouter(st).Recheck(routing.Destination{EnrollmentID: "e-def", Location: routing.Location{Kind: routing.OutsideGit}}, time.Now())
	if v != routing.Wait {
		t.Fatalf("a record queued for the marked default = %s, want wait so the file stays", v)
	}
}

func TestOneRepairOfTheSameDefaultClearsAWorkspaceLossOnceAccessIsBack(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	lost := activeTeam("e-def", "team-default", personalOrgID, true, now)
	lost.Refusals, lost.LastError, lost.RefusedAt = 2, routing.OrgAccessLost, now
	cfg, _, alice := repairRig(t, lost)
	d := Deps{
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return fetchedDefault(now), nil },
	}
	if id, err := d.RepairDefault(t.Context(), cfg); err != nil || id != "e-def" {
		t.Fatalf("RepairDefault of the same project = %q, %v", id, err)
	}
	st, _, _ := routing.Load(cfg.StateDir, "default")
	if def, ok := st.Default(); !ok || def.EnrollmentID != "e-def" || def.Refusals != 0 {
		t.Fatalf("Default() = %+v, %v after one repair; want e-def back without waiting for the 24h refresh", def, ok)
	}
}

func TestAMarkedRefusedTeamKeepsTheDailyRefreshSchedule(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	refused := activeTeam("e-def", "team-default", personalOrgID, true, now)
	refused.Refusals, refused.LastError, refused.RefusedAt, refused.Contradicted = 2, routing.OrgAccessLost, now.Add(-time.Hour), "team-other"
	cfg, _, _ := repairRig(t, refused)
	d := Deps{LoadConfig: func() (*config.Config, error) { return cfg, nil }}
	ref := d.TeamRefresher(nil)
	if got := ref.Every("e-def"); got != RefusedRecheck {
		t.Fatalf("Every(refused and marked) = %v, want %v", got, RefusedRecheck)
	}
	if !ref.Fetched("e-def").Equal(refused.RefusedAt) {
		t.Fatalf("Fetched(refused and marked) = %v, want %v", ref.Fetched("e-def"), refused.RefusedAt)
	}
}
