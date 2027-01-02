package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestADamagedConfigSaysHowToRecover(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	path := config.Path(testApp.dir)
	for _, damaged := range []string{"", `{"profiles":`, "\x00\x00"} {
		put(t, path, damaged)
		for _, tc := range []struct{ args, advice string }{
			{"setup --harness codex", "move it aside, then run `terma setup`"},
			{"doctor", "move it aside, then run `terma setup`"},
			{"teardown --yes --sign-out", "move it aside, then run `terma teardown --sign-out` again"},
		} {
			args := strings.Fields(tc.args)
			out, err := runTerma(t, args...)
			if err == nil {
				t.Fatalf("terma %v passed with the config %q:\n%s", args, damaged, out)
			}
			if said := out + err.Error(); !strings.Contains(said, path) || !strings.Contains(said, tc.advice) {
				t.Errorf("terma %v with the config %q says %q", args, damaged, said)
			}
			if data, _ := os.ReadFile(path); string(data) != damaged {
				t.Fatalf("terma %v changed the damaged file to %q", args, data)
			}
		}
	}
	if err := os.Rename(path, path+".aside"); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "teardown", "--yes", "--sign-out"); err != nil || !strings.Contains(out, "Signed out.") {
		t.Fatalf("the advice did not sign out: %v\n%s", err, out)
	}
}
