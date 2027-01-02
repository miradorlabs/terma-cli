package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
)

func TestASignOutTheServerDidNotHearSaysTheSessionMayLive(t *testing.T) {
	for _, command := range []string{"teardown --yes --sign-out", "nate --yes"} {
		t.Run(command, func(t *testing.T) {
			f := newFakeAuth(t)
			setupMachine(t, f)
			nateBin := t.TempDir() + "/terma"
			stubNateBinary(t, nateBin)
			broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(broken.Close)
			t.Setenv("TERMA_AUTH_URL", broken.URL)
			cred := storedSession(f)
			cred.AuthURL = broken.URL
			if err := saveSignIn(testApp.dir, cred); err != nil {
				t.Fatal(err)
			}
			out, err := runTerma(t, strings.Fields(command)...)
			if err != nil {
				t.Fatalf("%s: %v\n%s", command, err, out)
			}
			if !strings.Contains(out, "may stay valid on the server until it expires") {
				t.Errorf("%s does not say the session may still be valid:\n%s", command, out)
			}
			for line := range strings.Lines(out) {
				if strings.TrimSpace(line) == "Signed out." {
					t.Errorf("%s claims a full sign-out:\n%s", command, out)
				}
			}
			if _, err := auth.LoadCredential(testApp.dir, "default"); err == nil {
				t.Errorf("%s kept the sign-in", command)
			}
		})
	}
}
