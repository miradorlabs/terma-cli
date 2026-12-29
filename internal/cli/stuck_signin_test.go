package cli

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func withoutARecoverRoute(f *fakeAuth) {
	serve := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/user/token/recover" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"UNAUTHENTICATED","message":"missing credential"}}`))
			return
		}
		serve.ServeHTTP(w, r)
	})
}

func interruptedSignIn(t *testing.T, expired, inDoubt time.Duration) string {
	t.Helper()
	var project routing.Project
	f, account := routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
		project = stateProject(f, orgA().ID, projectsAcmeWeb, false, "github.com/acme/web")
		_, err := s.Select(project)
		return err
	})
	withoutARecoverRoute(f)
	hookruntest.RelayOn(t, testApp.stateDir)
	cred := storedSessionOf(f, "alice")
	cred.RefreshToken = refreshTokenPrefix + "interrupted"
	cred.ExpiresAt = time.Now().Add(-expired)
	cred.RefreshInDoubtSince = time.Now().Add(-inDoubt)
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	st, _, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	s, err := spool.Open(filepath.Join(testApp.stateDir, spool.Dir))
	if err != nil {
		t.Fatal(err)
	}
	s.Bind(account)
	if err := s.Append(spool.Event{Name: "terma.session.start", SessionID: "s-1", Profile: config.DefaultProfile,
		Enrollment: st.Projects[0].EnrollmentID, Repository: config.Repository{Origin: "github.com/acme/web"}}); err != nil {
		t.Fatal(err)
	}
	return account
}

func checkLine(out, name string) string {
	for line := range strings.Lines(out) {
		if strings.Contains(line, name) {
			return line
		}
	}
	return ""
}

func TestAnInterruptedSignInIsNamedByStatusAndDoctor(t *testing.T) {
	account := interruptedSignIn(t, time.Hour, time.Hour)

	out, _ := runTerma(t, "doctor")
	if line := checkLine(out, "signed in"); !strings.Contains(out, "refresh was interrupted") || strings.Contains(line, "✓") {
		t.Errorf("doctor does not name the interrupted sign-in:\n%s", out)
	}
	if line := checkLine(out, "backend receives events"); !strings.Contains(line, "nothing was sent") || !strings.Contains(out, "missing credential") {
		t.Errorf("doctor's delivery did not meet the server's answer:\n%s", out)
	}
	if strings.Contains(out, "check the network") || !strings.Contains(out, "terma setup") {
		t.Errorf("doctor blames the network for an interrupted sign-in:\n%s", out)
	}
	if lane := auth.Account(testApp.dir, config.DefaultProfile, ""); lane != "" && lane != account {
		t.Errorf("doctor moved the sign-in to %q", lane)
	}

	out, _ = runTerma(t, "status")
	if line := checkLine(out, "Account"); !strings.Contains(line, "interrupted") || !strings.Contains(out, "terma setup") {
		t.Errorf("status does not name the interrupted sign-in:\n%s", out)
	}
}

func TestARefreshUnderWayIsNotCalledInterrupted(t *testing.T) {
	for name, tc := range map[string]struct{ expired, inDoubt time.Duration }{
		"sent just now":             {time.Hour, time.Second},
		"the access token is valid": {-30 * time.Minute, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			interruptedSignIn(t, tc.expired, tc.inDoubt)
			if out, _ := runTerma(t, "status"); strings.Contains(out, "interrupted") {
				t.Errorf("status:\n%s", out)
			}
		})
	}
}

func TestADamagedFileIsNamedWithItsWayOut(t *testing.T) {
	for name, tc := range map[string]struct {
		path   func(dir string) string
		damage func(t *testing.T, path string)
	}{
		"sign-in cut short": {config.CredentialsPath, func(t *testing.T, path string) { overwrite(t, path, `{"default": {"user_`) }},
		"sign-in unreadable": {config.CredentialsPath, func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		"config cut short": {config.Path, func(t *testing.T, path string) { overwrite(t, path, `{"profiles": {`) }},
	} {
		t.Run(name, func(t *testing.T) {
			routedMachine(t, "alice", nil)
			path := tc.path(testApp.dir)
			tc.damage(t, path)
			for _, command := range []string{"status", "doctor"} {
				out, err := runTerma(t, command)
				if err != nil {
					out += err.Error()
				}
				flat := strings.Join(strings.Fields(out), " ")
				if !strings.Contains(strings.ReplaceAll(out, "\n", ""), filepath.Base(path)) || !strings.Contains(flat, "move it aside") || !strings.Contains(flat, "terma setup") {
					t.Errorf("%s does not name %s with its way out:\n%s", command, filepath.Base(path), out)
				}
			}
		})
	}
}

func overwrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hookOutput(t *testing.T, event, payload string) string {
	t.Helper()
	var out bytes.Buffer
	if status := testApp.runHook(t.Context(), event, nil, strings.NewReader(payload), &out, &bytes.Buffer{}); status != 0 {
		t.Fatalf("terma hook %s exited %d", event, status)
	}
	return out.String()
}

func signOutHere(t *testing.T) {
	t.Helper()
	if err := auth.DeleteCredential(testApp.dir, config.DefaultProfile); err != nil {
		t.Fatal(err)
	}
}

func TestSignedOutHooksCountWhatTheyDropAndKeepNothing(t *testing.T) {
	root := collectedRepo(t)
	signOutHere(t)
	here := `{"session_id":"thread-out","turn_id":"turn-1","source":"startup","prompt":"a private prompt","cwd":"` + root + `"}`
	hookOutput(t, "codex-session-start", here)
	hookOutput(t, "codex-user-prompt-submit", here)
	hookOutput(t, "codex-session-end", here)
	if losses, err := spool.ReadLosses(filepath.Join(testApp.stateDir, spool.Dir), time.Now()); err != nil || losses.Counts["signed_out"] != 2 {
		t.Errorf("losses = %+v (%v), want 2 signed_out", losses, err)
	}
	elsewhere := t.TempDir()
	t.Chdir(elsewhere)
	hookOutput(t, "codex-session-start", `{"session_id":"thread-else","source":"startup","cwd":"`+elsewhere+`"}`)
	if losses, _ := spool.ReadLosses(filepath.Join(testApp.stateDir, spool.Dir), time.Now()); losses.Counts["signed_out"] != 2 {
		t.Errorf("a place that is not collected was counted: %+v", losses)
	}
	_ = filepath.WalkDir(testApp.stateDir, func(path string, d os.DirEntry, _ error) error {
		if d == nil || d.IsDir() {
			return nil
		}
		if data, _ := os.ReadFile(path); bytes.Contains(data, []byte("private prompt")) || bytes.Contains(data, []byte("thread-out")) {
			t.Errorf("a signed-out hook kept something of the session in %s", path)
		}
		return nil
	})
	out, _ := runTerma(t, "status")
	if !strings.Contains(out, "2 collected while signed out") {
		t.Errorf("status does not show what was lost:\n%s", out)
	}
}

func TestASessionOpenedWithoutAWorkingSignInSaysSoOnce(t *testing.T) {
	for _, agent := range []string{"session-start", "codex-session-start"} {
		t.Run(agent, func(t *testing.T) {
			t.Setenv("TERMA_COACH_HEADLESS", "1")
			root := collectedRepo(t)
			payload := func(source string) string {
				return `{"session_id":"thread-1","hook_event_name":"SessionStart","source":"` + source + `","cwd":"` + root + `"}`
			}
			if out := hookOutput(t, agent, payload("startup")); strings.Contains(out, "systemMessage") {
				t.Errorf("a working sign-in printed %q", out)
			}
			signOutHere(t)
			out := hookOutput(t, agent, payload("startup"))
			if !strings.Contains(out, `"systemMessage"`) || !strings.Contains(out, "terma setup") || !strings.Contains(out, "signed out") || strings.Contains(out, "hookSpecificOutput") {
				t.Errorf("signed out, the session start printed %q", out)
			}
			for _, source := range []string{"compact", "clear"} {
				if out := hookOutput(t, agent, payload(source)); out != "" {
					t.Errorf("after %s it said it again: %q", source, out)
				}
			}
			elsewhere := t.TempDir()
			t.Chdir(elsewhere)
			if out := hookOutput(t, agent, strings.ReplaceAll(payload("startup"), root, elsewhere)); out != "" {
				t.Errorf("a place that is not collected printed %q", out)
			}
		})
	}
}

func TestASessionOpenedWithAnInterruptedSignInSaysSo(t *testing.T) {
	t.Setenv("TERMA_COACH_HEADLESS", "1")
	root := collectedRepo(t)
	cred, err := auth.LoadCredential(testApp.dir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	cred.RefreshToken, cred.ExpiresAt, cred.RefreshInDoubtSince = refreshTokenPrefix+"interrupted", time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	out := hookOutput(t, "session-start", `{"session_id":"thread-1","hook_event_name":"SessionStart","source":"startup","cwd":"`+root+`"}`)
	if !strings.Contains(out, `"systemMessage"`) || !strings.Contains(out, "interrupted") || !strings.Contains(out, "terma setup") {
		t.Errorf("the session start printed %q", out)
	}
}
