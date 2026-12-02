package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func writeEarlierRouting(t *testing.T, account string, teams ...routing.Team) routing.State {
	t.Helper()
	st := routing.State{StateID: "earlier-state", Generation: 5, ConsentGeneration: 2, Profile: config.DefaultProfile, Account: account}
	for _, tm := range teams {
		if _, err := st.Select(tm); err != nil {
			t.Fatal(err)
		}
	}
	path, err := routing.StatePath(testApp.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return st
}

func earlierMachine(t *testing.T) (*fakeAuth, string) {
	t.Helper()
	f, account := routedMachine(t, "alice", nil)
	f.projects = workspace(defaultProject())
	f.policyBodies[teamsPersonalTeam] = defaultGlobalBody
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.Account = account }); err != nil {
		t.Fatal(err)
	}
	return f, account
}

func TestFirstRunRebuildsAnEarlierRoutingStateFromTheServer(t *testing.T) {
	f, account := earlierMachine(t)
	old := writeEarlierRouting(t, account,
		stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/stale"),
		stateTeam(f, orgB().ID, projectsIn(orgB().ID)[0].ID+"-legacy", false, "github.com/beta/core"),
		stateTeam(f, "legacy-personal-org", "legacy-personal-team", true))

	if _, _, err := routing.Load(testApp.stateDir, config.DefaultProfile); !errors.Is(err, routing.ErrRebuild) {
		t.Fatalf("an earlier state loads as %v, want it held until rebuilt", err)
	}
	if _, err := runTerma(t, "projects"); err == nil {
		t.Fatal("terma projects trusted an earlier routing state")
	}

	wrote, err := testApp.migrateRouting(context.Background())
	if err != nil || len(wrote) != 1 {
		t.Fatalf("migrateRouting = %v, %v; want the state rebuilt", wrote, err)
	}
	st := loadState(t)
	if st.Format != routing.Format || st.Generation != old.Generation+1 || st.StateID == old.StateID || st.Account != account {
		t.Fatalf("rebuilt state = %+v, want a new generation of the same account", st)
	}
	var ids []string
	for _, tm := range st.Teams {
		ids = append(ids, tm.TeamID)
		if tm.OrganizationID != orgA().ID {
			t.Fatalf("rebuilt state kept a project outside the personal workspace: %+v", tm)
		}
	}
	if !slices.Equal(ids, []string{acmeAPI, teamsPersonalTeam}) {
		t.Fatalf("rebuilt projects = %v, want Acme API and the default project last", ids)
	}
	if api := st.Teams[0]; !slices.Equal(api.Policy.Repositories, []string{"github.com/acme/api"}) {
		t.Fatalf("Acme API kept its earlier policy instead of the server's: %+v", api.Policy)
	}
	if def := st.Teams[1]; !def.Personal || !def.Policy.Global() {
		t.Fatalf("default project = %+v, want Personal and global", def)
	}
	if !routing.UnknownToPersonal(st, time.Now()) {
		t.Fatal("after the rebuild an unknown location should go to the default project")
	}
	if p := mustProfile(t); p.OrganizationID != orgA().ID {
		t.Fatalf("profile organization = %s, want the personal workspace", p.OrganizationID)
	}

	if wrote, err := testApp.migrateRouting(context.Background()); err != nil || len(wrote) != 0 {
		t.Fatalf("second migrateRouting = %v, %v; want nothing to do", wrote, err)
	}
}

func TestFirstRunRebuildKeepsAccountIsolation(t *testing.T) {
	f, _ := earlierMachine(t)
	other := storedSessionOf(f, "bob").Account()
	old := writeEarlierRouting(t, other, stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
	if wrote, err := testApp.migrateRouting(context.Background()); err != nil || len(wrote) != 0 {
		t.Fatalf("migrateRouting = %v, %v; want another account's state left alone", wrote, err)
	}
	got, ok, err := routing.LoadForRebuild(testApp.stateDir, config.DefaultProfile)
	if err != nil || !ok || got.StateID != old.StateID || !got.Rebuild() {
		t.Fatalf("another account's earlier state changed: %+v, %v, %v", got, ok, err)
	}
}

func TestFirstRunRebuildFailureLeavesTheStateHeld(t *testing.T) {
	f, account := earlierMachine(t)
	old := writeEarlierRouting(t, account, stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
	f.projectsUnavailable = true
	if _, err := testApp.migrateRouting(context.Background()); err == nil {
		t.Fatal("a rebuild with no project listing succeeded")
	}
	got, ok, err := routing.LoadForRebuild(testApp.stateDir, config.DefaultProfile)
	if err != nil || !ok || got.StateID != old.StateID || !got.Rebuild() {
		t.Fatalf("a failed rebuild changed the state: %+v, %v, %v", got, ok, err)
	}
	if _, _, err := routing.Load(testApp.stateDir, config.DefaultProfile); !errors.Is(err, routing.ErrRebuild) {
		t.Fatalf("after a failed rebuild Load = %v, want ErrRebuild", err)
	}
}

func TestSetupRebuildsAnEarlierRoutingState(t *testing.T) {
	f, account := earlierMachine(t)
	old := writeEarlierRouting(t, account, stateTeam(f, orgB().ID, "legacy-team", false, "github.com/beta/core"))
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup over an earlier state: %v\n%s", err, out)
	}
	st := loadState(t)
	if st.Format != routing.Format || st.StateID == old.StateID || st.Generation != old.Generation+1 {
		t.Fatalf("setup state = %+v, want a rebuilt generation", st)
	}
	if n := len(st.Teams); n == 0 || !st.Teams[n-1].Personal || slices.ContainsFunc(st.Teams, func(tm routing.Team) bool { return tm.TeamID == "legacy-team" }) {
		t.Fatalf("setup rebuilt %+v, want the workspace's projects with the default last", st.Teams)
	}
}
