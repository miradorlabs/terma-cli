package cli

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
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
	def, _ := st.Default()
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
				released := stateTeam(f, orgA().ID, acmeAPI, true)
				released.Policy.Default, released.Policy.DefaultKnown = false, false
				marked, err = s.Select(released)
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
			if !st.Teams[n-1].Personal || st.Teams[n-1].TeamID != teamsPersonalTeam {
				t.Fatalf("state = %v, want the server's default last", teamIDs(st))
			}
			if _, ok := st.Default(); !ok {
				t.Fatalf("state = %v, want the server's default last", teamIDs(st))
			}
		})
	}
}

func TestADesktopGrantNamingTheDefaultSelectsItOnce(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	gateway.projects = workspace(defaultProject())
	gateway.policyBodies = map[string]string{teamsPersonalTeam: defaultGlobalBody}
	gateway.grant("default-only", deskUser)
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID)+`{"code":"default-only"}`+"\n", teamsPersonalTeam); err != nil {
		t.Fatalf("desktop setup of the default project: %v\n%s%s", err, out, stderr)
	}
	st := loadState(t)
	if got := teamIDs(st); !slices.Equal(got, []string{teamsPersonalTeam}) {
		t.Fatalf("enrolled %v, want the default project once", got)
	}
	if def, ok := st.Default(); !ok || def.TeamID != teamsPersonalTeam {
		t.Fatalf("Default() = %+v, %v; want the default confirmed by its policy", def, ok)
	}
}

func TestSelectingTheDefaultConfirmsItOnlyFromItsPolicy(t *testing.T) {
	f, _ := signedInRoutedMachine(t, func(f *fakeAuth, s *routing.State) error {
		_, err := s.Select(stateTeam(f, orgA().ID, acmeAPI, false, "github.com/acme/api"))
		return err
	})
	f.policyBodies[teamsPersonalTeam] = `{"is_default":false,` + strings.TrimPrefix(defaultGlobalBody, `{"is_default":true,`)
	before := loadState(t)
	if _, _, err := teamsJSON(t, "--select", teamsPersonalTeam); !errors.Is(err, routing.ErrDefaultContradiction) {
		t.Fatalf("selecting the listed default whose policy says otherwise = %v, want a contradiction", err)
	}
	if after := loadState(t); after.Generation != before.Generation {
		t.Fatalf("a refused select wrote the state: %v", teamIDs(after))
	}
	f.policyBodies[teamsPersonalTeam] = defaultGlobalBody
	if _, out, err := teamsJSON(t, "--select", teamsPersonalTeam); err != nil {
		t.Fatalf("selecting the default: %v\n%s", err, out)
	}
	if def, ok := loadState(t).Default(); !ok || def.TeamID != teamsPersonalTeam || !def.Policy.Default {
		t.Fatalf("Default() = %+v, %v; want the selected default confirmed", def, ok)
	}
}

func TestDeselectingTheServersDefaultIsRefusedWhileNoDefaultIsConfirmed(t *testing.T) {
	signedInRoutedMachine(t, func(f *fakeAuth, s *routing.State) error {
		if _, err := s.Select(stateTeam(f, orgA().ID, teamsPersonalTeam, false, "github.com/acme/default")); err != nil {
			return err
		}
		released := stateTeam(f, orgA().ID, acmeAPI, true)
		released.Policy.Default, released.Policy.DefaultKnown = false, false
		_, err := s.Select(released)
		return err
	})
	before := loadState(t)
	var enr string
	for _, tm := range before.Teams {
		if tm.TeamID == teamsPersonalTeam {
			enr = tm.EnrollmentID
		}
	}
	for _, ref := range []string{enr, teamsPersonalTeam} {
		if _, _, err := teamsJSON(t, "--deselect", ref); err == nil || !strings.Contains(err.Error(), defaultAlwaysOn) {
			t.Fatalf("deselecting the server's default (%s) = %v, want a refusal", ref, err)
		}
	}
	after := loadState(t)
	if after.Generation != before.Generation {
		t.Fatalf("a refused deselect wrote the state: %v", teamIDs(after))
	}
}

const otherSaysDefaultBody = `{"is_default":true,"policy":{"version":"1.1","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"git_hooks":true,"global":{}}},"revision":2,"updated_at":"2026-11-01T00:00:00Z"}`

func TestListAndPolicyNamingDifferentDefaultsCommitsNothing(t *testing.T) {
	t.Run("terma projects --select", func(t *testing.T) {
		f, _ := signedInRoutedMachine(t, func(f *fakeAuth, s *routing.State) error {
			_, err := s.Select(stateTeam(f, orgA().ID, teamsAcmeWeb, false, "github.com/acme/web"))
			return err
		})
		f.policyBodies[acmeAPI] = otherSaysDefaultBody
		before := loadState(t)
		if _, _, err := teamsJSON(t, "--select", acmeAPI); !errors.Is(err, routing.ErrDefaultContradiction) {
			t.Fatalf("selecting a project whose policy says default while the list names another = %v, want a contradiction", err)
		}
		if after := loadState(t); !slices.Equal(teamIDs(after), teamIDs(before)) || after.ConsentGeneration != before.ConsentGeneration {
			t.Fatalf("state went from %v to %v, want nothing committed", teamIDs(before), teamIDs(after))
		}
	})
	t.Run("setup --desktop-grant --project", func(t *testing.T) {
		gateway := grantSandbox(t)
		t.Setenv("TERMA_POLICY_STUB", "")
		gateway.projects = workspace(defaultProject())
		gateway.policyBodies = map[string]string{teamsPersonalTeam: defaultGlobalBody, acmeAPI: otherSaysDefaultBody}
		gateway.grant("other-default", deskUser)
		out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID)+`{"code":"other-default"}`+"\n", acmeAPI)
		if err == nil || !strings.Contains(out+stderr+err.Error(), "disagree") {
			t.Fatalf("desktop setup of a project whose policy says default while the list names another = %v, want a contradiction\n%s%s", err, out, stderr)
		}
		if st, found, _ := routing.Load(testApp.stateDir, config.DefaultProfile); found && len(st.Teams) > 0 {
			t.Fatalf("desktop setup committed %v", teamIDs(st))
		}
	})
}

func TestSelectingTheDefaultSelectedAsAnOrdinaryProjectPromotesIt(t *testing.T) {
	var enr string
	signedInRoutedMachine(t, func(f *fakeAuth, s *routing.State) error {
		ordinary := stateTeam(f, orgA().ID, teamsPersonalTeam, false, "github.com/acme/default")
		ordinary.Policy.DefaultKnown = false
		var err error
		enr, err = s.Select(ordinary)
		return err
	})
	if _, out, err := teamsJSON(t, "--select", teamsPersonalTeam); err != nil {
		t.Fatalf("selecting the default that is ticked as an ordinary project: %v\n%s", err, out)
	}
	if def, ok := loadState(t).Default(); !ok || def.EnrollmentID != enr {
		t.Fatalf("Default() = %+v, %v; want the default promoted under its enrollment %s", def, ok, enr)
	}
}

func TestADesktopGrantOfTheDefaultStoresItsNewestPolicy(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	gateway.projects = workspace(defaultProject())
	newer := strings.Replace(strings.Replace(defaultGlobalBody, `"revision":2`, `"revision":3`, 1), `"exclude_prompts":false`, `"exclude_prompts":true`, 1)
	var mu sync.Mutex
	fetches := 0
	gateway.onPolicy = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("project_id") != teamsPersonalTeam {
			return false
		}
		mu.Lock()
		fetches++
		body := defaultGlobalBody
		if fetches > 1 {
			body = newer
		}
		mu.Unlock()
		fmt.Fprint(w, body)
		return true
	}
	gateway.grant("newest", deskUser)
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID)+`{"code":"newest"}`+"\n", teamsPersonalTeam); err != nil {
		t.Fatalf("desktop setup of the default: %v\n%s%s", err, out, stderr)
	}
	def, ok := loadState(t).Default()
	if !ok || def.Policy.Revision != 3 || def.Policy.IncludePrompts {
		t.Fatalf("Default() = %+v, %v after %d policy fetches; want the newest revision stored with prompts excluded", def.Policy, ok, fetches)
	}
}
