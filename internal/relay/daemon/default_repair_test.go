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

func TestRepairDefaultConvergesUnderConcurrentRefreshes(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	legacy := activeTeam("e-legacy", "team-legacy", "org-shared", false, now, "github.com/acme/*")
	cfg, _, alice := repairRig(t, legacy)
	var bumps atomic.Int32
	d := Deps{
		LiveAccount: func(*config.Config) string {
			if bumps.Add(1) <= 2 {
				if _, err := routing.Update(cfg.StateDir, "default", routing.Expect{Account: alice}, func(s *routing.State) error {
					s.Teams[0].LastError = routing.ErrorClass("transient-" + string(rune('a'+bumps.Load())))
					return nil
				}); err != nil {
					t.Errorf("concurrent refresh: %v", err)
				}
			}
			return alice
		},
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return fetchedDefault(now), nil },
	}
	id, err := d.RepairDefault(t.Context(), cfg)
	if err != nil || id == "" {
		t.Fatalf("RepairDefault under concurrent refreshes = %q, %v", id, err)
	}
	if st, _, _ := routing.Load(cfg.StateDir, "default"); len(st.Teams) != 2 || !st.Teams[1].Personal || st.Teams[0].LastError == "" {
		t.Fatalf("state = %+v, want the refreshes kept and the default added", st)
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
	changed := make(chan string, 4)
	d := Deps{
		RepairEvery: 50 * time.Millisecond, RepairDiscover: 20 * time.Millisecond,
		LoadConfig:  func() (*config.Config, error) { return cfg, nil },
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return fetchedDefault(now), nil },
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go d.RepairDefaults(ctx, func(ids ...string) { changed <- ids[0] })
	select {
	case id := <-changed:
		st, _, _ := routing.Load(cfg.StateDir, "default")
		if len(st.Teams) != 1 || st.Teams[0].EnrollmentID != id || !st.Teams[0].Personal {
			t.Fatalf("state = %+v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an empty person-lane state was never repaired")
	}
}

func TestRepairDefaultsCorrectsADefaultTheReleasedCLIDerivedFromTheWorkspaceType(t *testing.T) {
	now := time.Now().UTC()
	marked := activeTeam("e-x", "team-x", personalOrgID, true, now)
	marked.Policy.Default = false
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
		if len(ids) != 2 {
			t.Fatalf("changed enrollments = %v, want both", ids)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a default the server does not mark as default was never corrected")
	}
}

func TestRepairDefaultRecordsADefaultTheServerConfirms(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	unverified := activeTeam("e-def", "team-default", personalOrgID, true, now)
	unverified.Policy.Default = false
	cfg, before, alice := repairRig(t, unverified)
	d := Deps{
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) { return fetchedDefault(now), nil },
	}
	if id, err := d.RepairDefault(t.Context(), cfg); id != "e-def" || err != nil {
		t.Fatalf("RepairDefault of a default the server confirms = %q, %v; want it recorded as confirmed", id, err)
	}
	st, _, _ := routing.Load(cfg.StateDir, "default")
	if len(st.Teams) != 1 || st.Teams[0].EnrollmentID != "e-def" || !st.DefaultSettled() || st.ConsentGeneration != before.ConsentGeneration {
		t.Fatalf("state = %+v, want the same enrollment, now settled, with no consent change", st)
	}
	if id, err := d.RepairDefault(t.Context(), cfg); id != "" || err != nil {
		t.Fatalf("a second RepairDefault = %q, %v; want nothing to do", id, err)
	}
}
