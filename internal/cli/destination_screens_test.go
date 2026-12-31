package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestSignedInScreensHideHowTheAccountIsOrganized(t *testing.T) {
	const saved = "saved destination:  your user profile"
	enroll := func(change func(*routing.Project)) func(*testing.T) {
		return func(t *testing.T) {
			st := loadState(t)
			if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, routing.Expect{Account: st.Account, StateID: st.StateID}, func(st *routing.State) error {
				change(&st.Projects[0])
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	refused := func(n int, why routing.ErrorClass) func(*testing.T) {
		return enroll(func(p *routing.Project) { p.Refusals, p.RefusedAt, p.LastError = n, time.Now(), why })
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T)
		saved  string
	}{
		{"active", func(*testing.T) {}, saved + "\n"},
		{"suspended, not found", refused(1, routing.Terminal), saved + " (nothing is sent now)"},
		{"refused, not found", refused(2, routing.Terminal), saved + " (nothing is sent now)"},
		{"refused, no access", refused(2, routing.OrgAccessLost), saved + " (nothing is sent now)"},
		{"sign-in needed", enroll(func(p *routing.Project) { p.SignInNeeded = true }), saved + " (nothing is sent now)"},
		{"torn down", func(t *testing.T) {
			if out, err := runTerma(t, "teardown", "--yes", "--sign-out"); err != nil {
				t.Fatalf("teardown: %v\n%s", err, out)
			}
		}, saved + " (nothing is sent now)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := newFakeAuth(t)
			gateway.orgs = []organization{orgA(), orgB()}
			setupMachine(t, gateway)
			if out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--no-browser"); err != nil {
				t.Fatalf("setup: %v\n%s", err, out)
			}
			tc.change(t)
			for _, args := range []string{"config show -o table", "config show -o table --project p2", "config profiles -o table",
				"status", "status --project p2", "doctor", "projects", "route explain", "history upload --dry-run", "spool flush"} {
				out, err := runTerma(t, strings.Fields(args)...)
				if err != nil {
					out += err.Error()
				}
				for _, hidden := range []string{orgA().Name, orgB().Name, personalProject(), orgA().ID, accountModelPattern.FindString(out)} {
					if hidden != "" && strings.Contains(out, hidden) {
						t.Errorf("terma %s shows %q:\n%s", args, hidden, out)
					}
				}
				if args == "config show -o table" && !strings.Contains(out, tc.saved) {
					t.Errorf("terma %s does not say %q:\n%s", args, tc.saved, out)
				}
			}
		})
	}
}
