package cli

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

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

func TestAPausedSetupNeverUndoesANewerDefault(t *testing.T) {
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
			y := stateTeam(gateway, orgA().ID, acmeAPI, true)
			if _, err := routing.UpdateSelection(testApp.stateDir, st.Profile, st.ExpectConsent(), func(s *routing.State) error {
				_, _, err := s.EnsureDefault(orgA().ID, y.AuthURL, y)
				return err
			}); err != nil {
				t.Errorf("install Y as the default mid-setup: %v", err)
			}
		})
		return false
	}
	out, err := runTerma(t, "setup", "--harness", "codex", "--yes")
	if err == nil || !errors.Is(err, routing.ErrStaleGeneration) || !strings.Contains(err.Error(), "your projects changed while setup ran") {
		t.Fatalf("setup resumed after another writer installed Y = %v, want it to stop\n%s", err, out)
	}
	def, ok := routing.DefaultTeam(loadState(t))
	if !ok || def.TeamID != acmeAPI {
		t.Fatalf("default after the paused setup = %+v, want Y (%s) intact", def, acmeAPI)
	}
}
