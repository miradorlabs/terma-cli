package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func signedInMachine(t *testing.T) {
	t.Helper()
	gateway := newFakeAuth(t)
	gateway.orgs = []organization{orgA(), orgB()}
	gateway.policyBody = `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`
	setupMachine(t, gateway)
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--no-browser"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "remote", "add", "origin", "https://github.com/acme/app.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(repo)
}

func changeEnrollment(t *testing.T, change func(*routing.Project)) {
	t.Helper()
	st := loadState(t)
	if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, routing.Expect{Account: st.Account, StateID: st.StateID}, func(st *routing.State) error {
		change(&st.Projects[0])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func assertAccountHidden(t *testing.T, command, out string) {
	t.Helper()
	for _, hidden := range []string{orgA().Name, orgB().Name, personalProject(), orgA().ID, accountModelPattern.FindString(out)} {
		if hidden != "" && strings.Contains(out, hidden) {
			t.Errorf("terma %s shows %q:\n%s", command, hidden, out)
		}
	}
}

func TestSignedInScreensHideHowTheAccountIsOrganized(t *testing.T) {
	enroll := func(change func(*routing.Project)) func(*testing.T) {
		return func(t *testing.T) { changeEnrollment(t, change) }
	}
	refused := func(n int, why routing.ErrorClass) func(*testing.T) {
		return enroll(func(p *routing.Project) { p.Refusals, p.RefusedAt, p.LastError = n, time.Now(), why })
	}
	const nowhere = "Nowhere. Nothing is sent."
	for _, tc := range []struct {
		name                    string
		change                  func(*testing.T)
		auth, projects, explain string
	}{
		{"active", func(*testing.T) {}, "cli token", "Sending to    your user profile", "your user profile"},
		{"suspended, not found", refused(1, routing.Terminal), "cli token", nowhere, "Terma could not find it"},
		{"refused, not found", refused(2, routing.Terminal), "cli token", nowhere, "Terma could not find it"},
		{"refused, no access", refused(2, routing.OrgAccessLost), "cli token", nowhere, "your account no longer has access to it"},
		{"sign-in needed", enroll(func(p *routing.Project) { p.SignInNeeded = true }), "cli token", nowhere, "sign in again"},
		{"retired sign-in", func(t *testing.T) {
			if err := auth.MarkRetired(testApp.dir, config.DefaultProfile, ""); err != nil {
				t.Fatal(err)
			}
		}, "not signed in", "", ""},
		{"torn down", func(t *testing.T) {
			if out, err := runTerma(t, "teardown", "--yes", "--sign-out"); err != nil {
				t.Fatalf("teardown: %v\n%s", err, out)
			}
		}, "not signed in", "terma setup", "terma setup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signedInMachine(t)
			tc.change(t)
			for _, screen := range [][2]string{
				{"config show -o table", "saved destination:  your user profile\n"},
				{"config show -o table", tc.auth},
				{"config show -o table --project p2", "requested project:  p2"},
				{"config profiles -o table", "your user profile"},
				{"status", ""},
				{"status --project p2", ""},
				{"doctor", ""},
				{"projects", tc.projects},
				{"route explain", tc.explain},
				{"history upload --dry-run", ""},
				{"spool flush", ""},
			} {
				out, err := runTerma(t, strings.Fields(screen[0])...)
				if err != nil {
					out += err.Error()
				}
				assertAccountHidden(t, screen[0], out)
				if !strings.Contains(out, screen[1]) {
					t.Errorf("terma %s does not say %q:\n%s", screen[0], screen[1], out)
				}
			}
		})
	}
}

func TestConfigTablesDoNotReadStateTheFormatFileDoesNotVouchFor(t *testing.T) {
	signedInMachine(t)
	for _, path := range []string{config.StateFormatFile, "routing"} {
		if err := os.RemoveAll(filepath.Join(testApp.stateDir, path)); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"config", "show", "-o", "table"}, {"config", "profiles", "-o", "table"}} {
			if out, err := runTerma(t, args...); err != nil || !strings.Contains(out, "your user profile") {
				t.Fatalf("terma %s without %s: %v\n%s", strings.Join(args, " "), path, err, out)
			}
		}
	}
}

func TestAFailedDeliveryNamesTheUserProfile(t *testing.T) {
	signedInMachine(t)
	ingest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":7,"message":"project not found","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"PROJECT_NOT_FOUND"}]}`))
	}))
	t.Cleanup(ingest.Close)
	t.Setenv("TERMA_OTLP_URL", ingest.URL)
	st := loadState(t)
	s := spoolForTest(t)
	s.Bind(st.Account)
	if err := s.Append(spool.Event{Name: semconv.TermaToolCallEvent, Profile: config.DefaultProfile, Enrollment: st.Projects[0].EnrollmentID,
		Repository: config.Repository{Origin: "github.com/acme/app"}}); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"spool flush --force", "doctor", "spool flush"} {
		out, err := runTerma(t, strings.Fields(command)...)
		if err == nil {
			t.Fatalf("terma %s succeeded with a refused delivery:\n%s", command, out)
		}
		out += err.Error()
		assertAccountHidden(t, command, out)
		if command == "spool flush --force" && (!strings.Contains(out, "retrying your user profile after") || !strings.Contains(out, "Terma could not find it (PROJECT_NOT_FOUND)")) {
			t.Errorf("terma %s does not say what was refused:\n%s", command, out)
		}
	}
}

func TestSetupNetworkFailuresLeaveOutTheRequest(t *testing.T) {
	for _, path := range []string{"/v1/organizations", "/v1/projects", "/v1/policy"} {
		t.Run(path, func(t *testing.T) {
			gateway := newFakeAuth(t)
			setupMachine(t, gateway)
			answer := gateway.srv.Config.Handler
			gateway.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == path {
					panic(http.ErrAbortHandler)
				}
				answer.ServeHTTP(w, r)
			})
			out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--no-browser")
			if err == nil || !strings.Contains(err.Error(), gateway.srv.URL) {
				t.Fatalf("setup = %v, want the unreachable server named\n%s", err, out)
			}
			assertAccountHidden(t, "setup", out+err.Error())
			if strings.Contains(err.Error(), path) {
				t.Fatalf("setup shows the request: %v", err)
			}
		})
	}
}
