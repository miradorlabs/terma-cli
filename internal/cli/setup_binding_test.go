package cli

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestSetupNeverCommitsOneAccountsDiscoveryIntoAnotherAccountsState(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("TERMA_POLICY_STUB", "")
	signInTo(t, gateway, orgA())
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("first setup: %v\n%s", err, out)
	}
	before := loadState(t)

	bob := storedSessionOf(gateway, "u-2")
	var once sync.Once
	gateway.onPolicy = func(http.ResponseWriter, *http.Request) bool {
		once.Do(func() {
			if err := saveSignIn(testApp.dir, bob); err != nil {
				t.Errorf("sign in as Bob mid-setup: %v", err)
			}
		})
		return false
	}
	out, err := runTerma(t, "setup", "--harness", "codex", "--yes")
	if err == nil || !errors.Is(err, routing.ErrAccountMismatch) || !strings.Contains(err.Error(), "signed in as another account") {
		t.Fatalf("setup whose profile was re-paired to Bob after discovering as Alice = %v, want a clear refusal\n%s", err, out)
	}
	after := loadState(t)
	if after.Account != before.Account || after.StateID != before.StateID || after.Generation != before.Generation {
		t.Fatalf("routing state changed from %s/%s gen %d to %s/%s gen %d", before.Account, before.StateID, before.Generation, after.Account, after.StateID, after.Generation)
	}
	if after.Account == bob.Account() {
		t.Fatal("Alice's discovered projects were committed into Bob's routing state")
	}
}

func TestAPausedSetupNeverUndoesANewerSelection(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("TERMA_POLICY_STUB", "")
	signInTo(t, gateway, orgA())
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("first setup: %v\n%s", err, out)
	}

	var once sync.Once
	gateway.onPolicy = func(http.ResponseWriter, *http.Request) bool {
		once.Do(func() {
			st := loadState(t)
			for _, tm := range st.Teams {
				if tm.TeamID == acmeAPI {
					if _, err := routing.UpdateSelection(testApp.stateDir, st.Profile, st.ExpectConsent(), func(s *routing.State) error {
						s.Deselect(tm.EnrollmentID)
						return nil
					}); err != nil {
						t.Errorf("deselect Y mid-setup: %v", err)
					}
				}
			}
		})
		return false
	}
	out, err := runTerma(t, "setup", "--harness", "codex", "--yes")
	if err == nil || !errors.Is(err, routing.ErrStaleGeneration) || !strings.Contains(err.Error(), "your projects changed while setup ran") {
		t.Fatalf("setup resumed after another writer deselected Y = %v, want it to stop\n%s", err, out)
	}
	if slices.Contains(teamIDs(loadState(t)), acmeAPI) {
		t.Fatalf("the paused setup re-added Y (%s) that another writer deselected", acmeAPI)
	}
}

func TestSetupRecoversAMalformedRoutingState(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("TERMA_POLICY_STUB", "")
	signInTo(t, gateway, orgA())
	path, err := routing.StatePath(testApp.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup over a malformed routing state: %v\n%s", err, out)
	}
	if def, ok := loadState(t).Default(); !ok || def.TeamID != teamsPersonalTeam {
		t.Fatalf("Default() = %+v, %v; want the state recovered with the default", def, ok)
	}
}
