package daemon

import (
	"os"
	"testing"
)

// A retired token starts no relay, and is kept to recognise the agents' settings by, whether
// or not its sign-in is known.
func TestARetiredTokenIsKeptUntilDiscarded(t *testing.T) {
	t.Parallel()
	for _, org := range []string{"org-a", ""} {
		stateDir, _, token := setUpRelay(t)
		for range 2 { // the second finds no token, and keeps the first one's record
			if err := RetireToken(stateDir, org, "https://auth.example"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := os.Stat(token); !os.IsNotExist(err) || setUp(stateDir) {
			t.Fatalf("org %q: a retired token still enables the relay: %v", org, err)
		}
		if kept, err := RetiredToken(stateDir); err != nil || kept != testToken {
			t.Fatalf("org %q: kept token = %q, %v", org, kept, err)
		}
		if err := DiscardRetiredToken(stateDir); err != nil {
			t.Fatal(err)
		}
		if kept, err := RetiredToken(stateDir); err != nil || kept != "" {
			t.Fatalf("org %q: a discarded token is still kept: %q, %v", org, kept, err)
		}
	}
}
