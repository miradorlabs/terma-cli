package cli

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
)

const otherProfile = "work"

func twoProfilesActiveInFile(t *testing.T, gateway *fakeAuth) {
	t.Helper()
	t.Run("seed", func(t *testing.T) {
		secret.RefuseForTest(t, testApp.dir, "user-credential/"+config.DefaultProfile)
		if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := auth.SaveCredential(testApp.dir, otherProfile, storedSessionOf(gateway, "u-2")); err != nil {
		t.Fatal(err)
	}
	if !auth.StoredInFile(testApp.dir, config.DefaultProfile) || auth.StoredInFile(testApp.dir, otherProfile) || config.InsecureStorage(testApp.dir) {
		t.Fatal("want the active profile in the plain-text fallback and the other profile in the keychain")
	}
}

func TestAFailedSetupRestoresEveryProfilesCredentialWhereItWas(t *testing.T) {
	for name, args := range map[string][]string{
		"--insecure-storage moved both into the file":  {"--insecure-storage"},
		"the keychain took the active file credential": nil,
	} {
		t.Run(name, func(t *testing.T) {
			gateway := newFakeAuth(t)
			gateway.orgsDown = true
			authSandbox(t, gateway)
			sandboxMachine(t)
			twoProfilesActiveInFile(t, gateway)

			out, err := runTerma(t, append([]string{"setup", "--harness", "codex"}, args...)...)
			if err == nil || !strings.Contains(err.Error(), "find your personal workspace") {
				t.Fatalf("setup should stop at the personal workspace: %v\n%s", err, out)
			}
			if config.InsecureStorage(testApp.dir) {
				t.Error("the plain-text setting outlived the failed setup")
			}
			if auth.StoredInFile(testApp.dir, otherProfile) {
				t.Error("the other profile's keychain credential was left in plain text")
			}
			if !auth.StoredInFile(testApp.dir, config.DefaultProfile) {
				t.Error("the active profile's credential was not put back in the file it was in")
			}
			for _, profile := range []string{config.DefaultProfile, otherProfile} {
				if _, err := auth.LoadCredential(testApp.dir, profile); err != nil {
					t.Errorf("the %s profile's sign-in is unreadable after the rollback: %v", profile, err)
				}
			}
		})
	}
}
