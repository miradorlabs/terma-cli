package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func seedProfileWithProject(t *testing.T, dir, stateDir, account string, serverKey bool) {
	t.Helper()
	now := time.Now().UTC()
	p := &config.Profile{
		Project:         "legacy_project",
		Account:         account,
		ServerKeySignIn: serverKey,
		AuthURL:         "https://api.example.com",
		OrganizationID:  "org_legacy",
	}
	if err := config.SaveFile(dir, &config.File{ActiveProfile: "default", Profiles: map[string]*config.Profile{"default": p}}); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}
	pol := config.Policy{
		Mode: config.ModeRepo, Repositories: []string{"github.com/acme/repo"},
		ProjectID: "legacy_project", OrganizationID: "org_legacy", AuthURL: "https://api.example.com",
		Revision: 1, FetchedAt: now,
	}
	if err := config.WriteJSON(filepath.Join(stateDir, config.PoliciesDir, "legacy_project.json"), pol, 0o600); err != nil {
		t.Fatalf("write policy: %v", err)
	}
	if !serverKey && account != "" {
		t.Setenv("TERMA_INSECURE_STORAGE", "1")
		if err := saveSignIn(dir, &auth.Credential{
			AuthURL: "https://api.example.com", UserID: account, SessionID: "sess-" + account,
		}); err != nil {
			t.Fatalf("saveSignIn: %v", err)
		}
	}
}

func seedRoutingState(t *testing.T, stateDir, account string) {
	t.Helper()
	now := time.Now().UTC()
	_, err := routing.Create(stateDir, "default", account, func(s *routing.State) error {
		_, err := s.Select(routing.Project{
			OrganizationID: "orgA", AuthURL: "https://api.example.com", ProjectID: "project_a",
			Policy: config.Policy{
				Mode: config.ModeRepo, Repositories: []string{"github.com/acme/repo"},
				ProjectID: "project_a", OrganizationID: "orgA", AuthURL: "https://api.example.com",
				Revision: 1, FetchedAt: now,
			},
		})
		return err
	})
	if err != nil {
		t.Fatalf("routing.Create: %v", err)
	}
	markReady(t, stateDir)
}

func TestHookProfileRetirementWithholdsNotificationsAndKeepsTheAccountLane(t *testing.T) {
	app := &App{dir: t.TempDir(), stateDir: t.TempDir(), version: "0.5.0"}
	account := auth.AccountKey("https://api.example.com", "user-a")
	seedProfileWithProject(t, app.dir, app.stateDir, "user-a", false)
	seedRoutingState(t, app.stateDir, account)
	if p := app.hookProfile(); !p.Routing.Usable() || p.Routing.WithholdNotifications {
		t.Fatal("active sign-in cannot receive notifications")
	}
	if err := auth.MarkRetired(app.dir, "default", "sess-user-a"); err != nil {
		t.Fatal(err)
	}
	if p := app.hookProfile(); !p.Routing.Usable() || p.Account != account || !p.Routing.WithholdNotifications {
		t.Fatalf("retired sign-in: account %q, routing %+v", p.Account, p.Routing)
	}
}

func TestHookProfileFailsClosedOnAccountMismatchCorruptAndMidReadRace(t *testing.T) {
	acctA := auth.AccountKey("https://api.example.com", "user-a")
	acctB := auth.AccountKey("https://api.example.com", "user-b")

	t.Run("missing routing state fails closed with zero fallback to Profile.Project", func(t *testing.T) {
		dir, stateDir := t.TempDir(), t.TempDir()
		seedProfileWithProject(t, dir, stateDir, "", true)
		app := &App{dir: dir, stateDir: stateDir, version: "0.5.0"}
		p := app.hookProfile()
		if p.Routing == nil || p.Routing.Usable() {
			t.Fatalf("Routing = %+v; want unusable fail-closed Routing when no routing state exists", p.Routing)
		}
		if p.ServerKey || p.Account != sendas.AccountUnreadable {
			t.Fatalf("missing routing state must fail closed: serverKey=%v account=%q", p.ServerKey, p.Account)
		}
	})

	t.Run("matching routing state activates routing", func(t *testing.T) {
		dir, stateDir := t.TempDir(), t.TempDir()
		seedProfileWithProject(t, dir, stateDir, "user-a", false)
		seedRoutingState(t, stateDir, acctA)
		app := &App{dir: dir, stateDir: stateDir, version: "0.5.0"}
		p := app.hookProfile()
		if p.Routing == nil || !p.Routing.Usable() {
			t.Fatalf("Routing not usable: %+v", p.Routing)
		}
		if p.Account != acctA {
			t.Fatalf("profile account = %q; want %q", p.Account, acctA)
		}
	})

	t.Run("State.Account != lane fails closed and never falls back to Profile.Project", func(t *testing.T) {
		dir, stateDir := t.TempDir(), t.TempDir()
		seedProfileWithProject(t, dir, stateDir, "user-a", false)
		seedRoutingState(t, stateDir, acctB)
		app := &App{dir: dir, stateDir: stateDir, version: "0.5.0"}
		p := app.hookProfile()
		if p.Routing == nil || p.Routing.Usable() {
			t.Fatalf("Routing should be non-nil and unusable on account mismatch: %+v", p.Routing)
		}
		if p.Account != sendas.AccountUnreadable {
			t.Fatalf("Account = %q; want %q", p.Account, sendas.AccountUnreadable)
		}
	})

	t.Run("corrupt routing state fails closed and never falls back to Profile.Project", func(t *testing.T) {
		dir, stateDir := t.TempDir(), t.TempDir()
		seedProfileWithProject(t, dir, stateDir, "", true)
		rpath, err := routing.StatePath(stateDir, "default")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(rpath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rpath, []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		app := &App{dir: dir, stateDir: stateDir, version: "0.5.0"}
		p := app.hookProfile()
		if p.Routing == nil || p.Routing.Usable() {
			t.Fatalf("corrupt routing state should fail closed: %+v", p.Routing)
		}
		if p.Account != sendas.AccountUnreadable {
			t.Fatalf("corrupt routing state account = %q; want %q", p.Account, sendas.AccountUnreadable)
		}
	})

	t.Run("routing state that changes during every read fails closed", func(t *testing.T) {
		dir, stateDir := t.TempDir(), t.TempDir()
		seedProfileWithProject(t, dir, stateDir, "user-a", false)
		seedRoutingState(t, stateDir, acctA)
		rpath, _ := routing.StatePath(stateDir, "default")
		app := &App{
			dir: dir, stateDir: stateDir, version: "0.5.0",
			betweenProfileReads: func() {
				future := time.Now().Add(2 * time.Second)
				_ = os.Chtimes(rpath, future, future)
			},
		}
		p := app.hookProfile()
		if p.Routing == nil || p.Routing.Usable() {
			t.Fatalf("mid-read mutation did not fail closed: %+v", p.Routing)
		}
		if p.Account != sendas.AccountUnreadable {
			t.Fatalf("mid-read mutation account = %q; want unreadable", p.Account)
		}
	})
}

func TestHookProfileSurvivesARefreshMidReadButNotAnAccountSwitch(t *testing.T) {
	t.Setenv("TERMA_PROFILE", "")
	const authURL = "https://api.example.com"
	acctA, acctB := auth.AccountKey(authURL, "user-a"), auth.AccountKey(authURL, "user-b")
	for _, tc := range []struct {
		name    string
		midRead func(t *testing.T, app *App)
		want    string
		next    string
	}{
		{"token refresh", func(t *testing.T, app *App) {
			if err := auth.UpdateCredential(app.dir, "default", &auth.Credential{
				AuthURL: authURL, UserID: "user-a", SessionID: "sess-user-a", ExpiresAt: time.Now().Add(time.Hour),
			}); err != nil {
				t.Fatal(err)
			}
		}, acctA, acctA},
		{"policy refresh", func(t *testing.T, app *App) {
			if _, err := routing.Update(app.stateDir, "default", routing.Expect{Account: acctA}, func(s *routing.State) error {
				s.Projects[0].Policy.FetchedAt = s.Projects[0].Policy.FetchedAt.Add(time.Second)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}, acctA, acctA},
		{"replaced routing state", func(t *testing.T, app *App) {
			if _, err := routing.Replace(app.stateDir, "default", nil, acctA, func(*routing.State) error { return nil }); err != nil {
				t.Fatal(err)
			}
		}, sendas.AccountUnreadable, acctA},
		{"account switch", func(t *testing.T, app *App) {
			if err := saveSignIn(app.dir, &auth.Credential{AuthURL: authURL, UserID: "user-b", SessionID: "sess-user-b"}); err != nil {
				t.Fatal(err)
			}
			if _, err := routing.Replace(app.stateDir, "default", nil, acctB, func(*routing.State) error { return nil }); err != nil {
				t.Fatal(err)
			}
		}, sendas.AccountUnreadable, acctB},
		{"signed out and back", func(t *testing.T, app *App) {
			if err := auth.DeleteCredential(app.dir, "default"); err != nil {
				t.Fatal(err)
			}
			app.betweenProfileReads = func() {
				app.betweenProfileReads = nil
				if err := auth.UpdateCredential(app.dir, "default", &auth.Credential{AuthURL: authURL, UserID: "user-a", SessionID: "sess-back"}); err != nil {
					t.Fatal(err)
				}
			}
		}, sendas.AccountUnreadable, acctA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &App{dir: t.TempDir(), stateDir: t.TempDir(), version: "0.5.0"}
			seedProfileWithProject(t, app.dir, app.stateDir, "user-a", false)
			seedRoutingState(t, app.stateDir, acctA)
			reads := 0
			app.betweenProfileReads = func() {
				if reads++; reads == 1 {
					tc.midRead(t, app)
				}
			}
			p := app.hookProfile()
			if p.Account != tc.want || p.Routing.Usable() != (tc.want == acctA) {
				t.Fatalf("account = %q, routing usable = %v; want %q", p.Account, p.Routing.Usable(), tc.want)
			}
			if p := app.hookProfile(); p.Account != tc.next {
				t.Fatalf("the next hook reads %q, want %q", p.Account, tc.next)
			}
		})
	}
}

func TestRoutedSnapshotIsUnreadableWhenTheServerKeySwitchesProjectMidRead(t *testing.T) {
	app := &App{dir: t.TempDir(), stateDir: t.TempDir(), version: "0.5.0"}
	seedProfileWithProject(t, app.dir, app.stateDir, "", true)
	seedRoutingState(t, app.stateDir, sendas.NoPersonLane)
	reads := 0
	_, lane, rt := app.routedSnapshot(func() (*config.Config, error) {
		cfg, err := config.Load(app.dir, app.stateDir, config.Overrides{})
		if reads++; reads == 1 {
			if err := config.UpdateProfile(app.dir, "default", func(p *config.Profile) { p.Project = "project_b" }); err != nil {
				t.Fatal(err)
			}
		}
		return cfg, err
	})
	if lane != sendas.AccountUnreadable || rt.Usable() {
		t.Fatalf("lane = %q, routing usable = %v after %d reads; want unreadable", lane, rt.Usable(), reads)
	}
}

func TestAProfileSwitchMidReadIsNotTakenForTheProfileTheHookBeganUnder(t *testing.T) {
	t.Setenv("TERMA_PROFILE", "")
	const authURL = "https://api.example.com"
	for _, tc := range []struct {
		name, user, account string
		serverKey           bool
	}{
		{"two profiles of one user", "user-a", auth.AccountKey(authURL, "user-a"), false},
		{"two server keys", "", sendas.NoPersonLane, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &App{dir: t.TempDir(), stateDir: t.TempDir(), version: "0.5.0"}
			seedProfileWithProject(t, app.dir, app.stateDir, tc.user, tc.serverKey)
			seedRoutingState(t, app.stateDir, tc.account)
			if !tc.serverKey {
				if err := auth.UpdateCredential(app.dir, "other", &auth.Credential{AuthURL: authURL, UserID: tc.user, SessionID: "sess-other"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := routing.Create(app.stateDir, "other", tc.account, func(s *routing.State) error {
				_, err := s.Select(routing.Project{OrganizationID: "orgB", AuthURL: authURL, ProjectID: "project_b", Policy: config.Policy{
					Mode: config.ModeRepo, Repositories: []string{"github.com/acme/repo"},
					ProjectID: "project_b", OrganizationID: "orgB", AuthURL: authURL, Revision: 1, FetchedAt: time.Now().UTC(),
				}})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			switched := false
			load := func() (*config.Config, error) {
				cfg, err := config.Load(app.dir, app.stateDir, config.Overrides{})
				if switched {
					return cfg, err
				}
				switched = true
				if err := config.UpdateFile(app.dir, func(f *config.File) {
					other := *f.Profiles["default"]
					other.Project, other.OrganizationID = "project_b", "orgB"
					f.Profiles["other"], f.ActiveProfile = &other, "other"
				}); err != nil {
					t.Fatal(err)
				}
				return cfg, err
			}
			if _, lane, rt := app.routedSnapshot(load); lane != sendas.AccountUnreadable || rt.Usable() {
				t.Fatalf("the hook reads account %q, routing usable = %v, profile %q; want an unreadable account", lane, rt.Usable(), rt.Profile)
			}
			if _, lane, rt := app.routedSnapshot(load); lane != tc.account || !rt.Usable() || rt.Profile != "other" {
				t.Fatalf("the next hook reads account %q, routing usable = %v, profile %q; want %q under the new profile", lane, rt.Usable(), rt.Profile, tc.account)
			}
		})
	}
}

func TestHookProfileRelayVersionSkewSupersedesAndWithholdsPlacements(t *testing.T) {
	dir, stateDir := t.TempDir(), t.TempDir()
	seedProfileWithProject(t, dir, stateDir, "", true)
	seedRoutingState(t, stateDir, sendas.NoPersonLane)

	relayDir := claim.Dir(stateDir)
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	unlockRelay, err := flock.TryLock(filepath.Join(relayDir, daemon.LockFile))
	if err != nil {
		t.Fatalf("lock relay: %v", err)
	}
	defer unlockRelay()
	unlockFollow, err := flock.TryLock(filepath.Join(relayDir, daemon.FollowLockFile))
	if err != nil {
		t.Fatalf("lock follow: %v", err)
	}
	defer unlockFollow()

	if err := config.WriteJSON(filepath.Join(relayDir, daemon.RunFile), daemon.RunInfo{
		PID: 42424, Version: "0.4.0", Routing: false,
	}, 0o600); err != nil {
		t.Fatalf("write RunFile: %v", err)
	}
	app := &App{dir: dir, stateDir: stateDir, version: "0.5.0"}
	p := app.hookProfile()
	if p.Routing == nil || !p.Routing.Usable() {
		t.Fatalf("Routing should still be usable: %+v", p.Routing)
	}
	if !p.Routing.WithholdPlacements {
		t.Fatal("WithholdPlacements = false for live !RunInfo.Routing relay; want true")
	}
	rep, err := os.ReadFile(filepath.Join(relayDir, daemon.ReplaceFile))
	if err != nil || strings.TrimSpace(string(rep)) != strconv.Itoa(42424) {
		t.Fatalf("ReplaceFile = %q (err=%v); want 42424", string(rep), err)
	}

	if err := config.WriteJSON(filepath.Join(relayDir, daemon.RunFile), daemon.RunInfo{
		PID: 42425, Version: "0.5.0", Routing: true,
	}, 0o600); err != nil {
		t.Fatalf("write RunFile: %v", err)
	}
	p2 := app.hookProfile()
	if p2.Routing == nil || p2.Routing.WithholdPlacements {
		t.Fatalf("WithholdPlacements = true for live RunInfo.Routing relay; want false")
	}

	if err := os.WriteFile(filepath.Join(relayDir, daemon.RunFile), nil, 0o600); err != nil {
		t.Fatalf("empty RunFile: %v", err)
	}
	if p := app.hookProfile(); !p.Routing.WithholdPlacements {
		t.Fatal("WithholdPlacements = false for a live relay with an empty record that does not hold the routing lock; want true")
	}
	unlockRouting, err := flock.TryLock(filepath.Join(relayDir, daemon.RoutingLockFile))
	if err != nil {
		t.Fatalf("lock routing: %v", err)
	}
	defer unlockRouting()
	if p := app.hookProfile(); p.Routing.WithholdPlacements {
		t.Fatal("WithholdPlacements = true for a live relay with an empty record that holds the routing lock; want false")
	}
}
