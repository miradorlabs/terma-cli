package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestProjectsAndStatusAgreeOnTheSignIn(t *testing.T) {
	for name, tc := range map[string]struct {
		lose func(t *testing.T, f *fakeAuth)
		says string
	}{
		"gone": {func(t *testing.T, _ *fakeAuth) {
			if err := auth.DeleteCredential(testApp.dir, config.DefaultProfile); err != nil {
				t.Fatal(err)
			}
		}, "not signed in — run `terma setup`"},
		"interrupted": {func(t *testing.T, f *fakeAuth) {
			cred := storedSession(f)
			cred.RefreshInDoubtSince, cred.ExpiresAt = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
			if err := saveSignIn(testApp.dir, cred); err != nil {
				t.Fatal(err)
			}
		}, "what is collected waits here — run `terma setup`"},
		"retired": {func(t *testing.T, f *fakeAuth) {
			cred := storedSession(f)
			cred.RetiredAt = time.Now()
			if err := saveSignIn(testApp.dir, cred); err != nil {
				t.Fatal(err)
			}
		}, "this sign-in is retired"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAuth(t)
			setupMachine(t, f)
			if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
				t.Fatalf("setup: %v\n%s", err, out)
			}
			if out, err := runTerma(t, "projects"); err != nil || !strings.Contains(out, "Sending to") || strings.Contains(out, "Not sending") {
				t.Fatalf("projects while signed in = %v:\n%s", err, out)
			}
			tc.lose(t, f)
			projects, err := runTerma(t, "projects")
			if err != nil {
				t.Fatalf("projects: %v\n%s", err, projects)
			}
			status, err := runTerma(t, "status")
			if err != nil {
				t.Fatalf("status: %v\n%s", err, status)
			}
			for command, out := range map[string]string{"projects": projects, "status": status} {
				if !strings.Contains(strings.Join(strings.Fields(out), " "), tc.says) {
					t.Errorf("terma %s does not say %q:\n%s", command, tc.says, out)
				}
			}
			if strings.Contains(projects, "All set") || strings.Contains(projects, "Sending to") {
				t.Errorf("terma projects still says all is well:\n%s", projects)
			}
		})
	}
}
