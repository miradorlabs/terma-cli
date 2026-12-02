package cli

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/policy"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func signedInRoutedMachine(t *testing.T, seed func(*fakeAuth, *routing.State) error) (*fakeAuth, string) {
	t.Helper()
	f, account := routedMachine(t, "alice", seed)
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		p.Account, p.OrganizationID = account, orgA().ID
	}); err != nil {
		t.Fatal(err)
	}
	return f, account
}

func TestSetupRerunOnALegacySharedOnlyStateAddsAndKeepsTheDefault(t *testing.T) {
	var legacy string
	f, _ := signedInRoutedMachine(t, func(f *fakeAuth, s *routing.State) error {
		var err error
		legacy, err = s.Select(stateTeam(f, "org-legacy-shared", "legacy-team", false, "github.com/legacy/*"))
		return err
	})
	f.policyBodies["legacy-team"] = policyBody("github.com/legacy/*")
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup over a legacy shared-only state: %v\n%s", err, out)
	}
	st := loadState(t)
	if n := len(st.Teams); n < 2 || st.Teams[0].EnrollmentID != legacy || !st.Teams[n-1].Personal || st.Teams[n-1].TeamID != teamsPersonalTeam {
		t.Fatalf("state = %v, want the legacy enrollment kept and the default added last", teamIDs(st))
	}
}

func TestScopedSetupKeepsTheDefault(t *testing.T) {
	signedInRoutedMachine(t, nil)
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--project", acmeAPI); err != nil {
		t.Fatalf("setup --project: %v\n%s", err, out)
	}
	if got := teamIDs(loadState(t)); !slices.Equal(got, []string{acmeAPI, teamsPersonalTeam}) {
		t.Fatalf("setup --project %s enrolled %v, want it and the default", acmeAPI, got)
	}
}

func TestDeselectByExactIDOnAStateWithNoDefaultAddsTheDefault(t *testing.T) {
	var web string
	signedInRoutedMachine(t, func(f *fakeAuth, s *routing.State) error {
		if _, err := s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api")); err != nil {
			return err
		}
		var err error
		web, err = s.Select(stateTeam(f, orgA().ID, teamsAcmeWeb, false, "github.com/acme/web"))
		return err
	})
	if _, out, err := teamsJSON(t, "--deselect", web); err != nil {
		t.Fatalf("projects --deselect <enrollment>: %v\n%s", err, out)
	}
	st := loadState(t)
	if got := teamIDs(st); !slices.Equal(got, []string{acmeAPI, teamsPersonalTeam}) {
		t.Fatalf("after deselecting by id: %v, want Acme API and the default", got)
	}
	def, _ := routing.DefaultTeam(st)
	if _, _, err := teamsJSON(t, "--deselect", def.EnrollmentID); err == nil || !strings.Contains(err.Error(), defaultAlwaysOn) {
		t.Fatalf("deselecting the default = %v, want a refusal", err)
	}
	if _, _, err := teamsJSON(t, "--deselect", teamsPersonalTeam); err == nil {
		t.Fatal("deselecting the default by its project id succeeded")
	}
	if got := teamIDs(loadState(t)); !slices.Equal(got, []string{acmeAPI, teamsPersonalTeam}) {
		t.Fatalf("a refused deselect changed the state: %v", got)
	}
}

func TestDeselectFailsWithoutChangesWhenTheDefaultCannotBeFound(t *testing.T) {
	var web string
	f, _ := signedInRoutedMachine(t, func(f *fakeAuth, s *routing.State) error {
		if _, err := s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api")); err != nil {
			return err
		}
		var err error
		web, err = s.Select(stateTeam(f, orgA().ID, teamsAcmeWeb, false, "github.com/acme/web"))
		return err
	})
	f.projects = map[string][]project{orgA().ID: projectsIn(orgA().ID)[:2]}
	before := loadState(t)
	if _, _, err := teamsJSON(t, "--deselect", web); err == nil {
		t.Fatal("a deselect on a state with no findable default succeeded")
	}
	if after := loadState(t); after.Generation != before.Generation {
		t.Fatalf("a failed deselect changed the state: %v", teamIDs(after))
	}
}

func TestTheRelaysDefaultLookupUsesOnlyTheStatesOwnSignIn(t *testing.T) {
	f, account := signedInRoutedMachine(t, nil)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.APIKey = testServerKey
	def, err := testApp.relayDefaultTeam(t.Context(), cfg, account)
	if err != nil || def.TeamID != teamsPersonalTeam || !def.Personal || def.OrganizationID != orgA().ID || def.AuthURL != f.srv.URL || !def.Policy.Global() {
		t.Fatalf("default lookup = %+v, %v", def, err)
	}
	if _, err := testApp.relayDefaultTeam(t.Context(), cfg, storedSessionOf(f, "bob").Account()); !errors.Is(err, policy.ErrCredentialAccount) {
		t.Fatalf("a lookup for another account = %v, want ErrCredentialAccount", err)
	}
	cfg.ServerKeySignIn = true
	if _, err := testApp.relayDefaultTeam(t.Context(), cfg, account); err == nil {
		t.Fatal("a server-key profile looked up a default project")
	}
}

func TestTheDefaultOfASetupTargetMustBeInThePersonalWorkspace(t *testing.T) {
	f, account := signedInRoutedMachine(t, nil)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	other := routing.Team{OrganizationID: orgB().ID, AuthURL: f.srv.URL, TeamID: betaCore}
	if _, err := testApp.setupDefaultTeam(t.Context(), cfg, account, other); err == nil || !strings.Contains(err.Error(), "personal workspace") {
		t.Fatalf("a default looked up in another workspace = %v, want a refusal", err)
	}
	own := routing.Team{OrganizationID: orgA().ID, AuthURL: f.srv.URL, TeamID: acmeAPI}
	if def, err := testApp.setupDefaultTeam(t.Context(), cfg, account, own); err != nil || def.TeamID != teamsPersonalTeam || !def.Personal {
		t.Fatalf("the personal workspace's default = %+v, %v", def, err)
	}
}

func TestSetupRefusesToTurnTheDefaultIntoAnotherProject(t *testing.T) {
	st := routing.State{Profile: config.DefaultProfile, Account: "0123456789abcdef"}
	def := routing.Team{OrganizationID: "org-p", AuthURL: "https://auth.example", TeamID: "team-x", Personal: true,
		Policy: config.Policy{Mode: config.ModeGlobal, TeamID: "team-x", OrganizationID: "org-p", AuthURL: "https://auth.example", FetchedAt: time.Now()}}
	if _, err := st.Select(def); err != nil {
		t.Fatal(err)
	}
	demoted := def
	demoted.Personal, demoted.Policy.Mode = false, config.ModeRepo
	if err := upsertTeam(&st, demoted, "", 0, false, time.Now()); err == nil {
		t.Fatal("upsertTeam swapped the default for an ordinary project")
	}
	if !st.Teams[0].Personal || len(st.Teams) != 1 {
		t.Fatalf("state changed: %+v", st.Teams)
	}
}

func TestSetupOverAStateTheReleasedCLIWroteCorrectsTheDefault(t *testing.T) {
	for _, args := range [][]string{nil, {"--project", acmeAPI}} {
		t.Run(strings.Join(append([]string{"setup"}, args...), " "), func(t *testing.T) {
			var marked string
			signedInRoutedMachine(t, func(f *fakeAuth, s *routing.State) error {
				var err error
				marked, err = s.Select(stateTeam(f, orgA().ID, acmeAPI, true))
				return err
			})
			if out, err := runTerma(t, append([]string{"setup", "--harness", "codex", "--yes"}, args...)...); err != nil {
				t.Fatalf("setup over a state marking %s as the default: %v\n%s", acmeAPI, err, out)
			}
			st := loadState(t)
			api := slices.IndexFunc(st.Teams, func(tm routing.Team) bool { return tm.TeamID == acmeAPI })
			n := len(st.Teams)
			if api < 0 || st.Teams[api].EnrollmentID != marked || st.Teams[api].Personal || st.Teams[api].Policy.Global() {
				t.Fatalf("state = %+v, want %s kept under its enrollment as an ordinary project", st.Teams, acmeAPI)
			}
			if !st.Teams[n-1].Personal || st.Teams[n-1].TeamID != teamsPersonalTeam || !st.DefaultSettled() {
				t.Fatalf("state = %v, want the server's default last", teamIDs(st))
			}
		})
	}
}
