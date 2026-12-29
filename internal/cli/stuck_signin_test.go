package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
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

func countGitCalls(t *testing.T) func() int {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the git shim is a shell script")
	}
	shims, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	if err := os.WriteFile(filepath.Join(shims, "git"), []byte("#!/bin/sh\necho call >> '"+calls+"'\nexit 128\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shims+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		data, _ := os.ReadFile(calls)
		return bytes.Count(data, []byte{'\n'})
	}
}

func TestSignedOutHooksRunNoGitAndKeepNothing(t *testing.T) {
	t.Setenv("TERMA_COACH_HEADLESS", "1")
	routedMachine(t, "alice", func(f *fakeAuth, s *routing.State) error {
		_, err := s.Select(stateProject(f, orgA().ID, projectsAcmeWeb, true))
		return err
	})
	hookruntest.RelayOn(t, testApp.stateDir)
	root := hookruntest.InitRepo(t)
	signOutHere(t)
	gitCalls := countGitCalls(t)
	for name, dir := range map[string]string{"in Git": root, "outside Git": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(dir)
			payload, err := json.Marshal(map[string]string{"session_id": "thread-out", "turn_id": "turn-1", "source": "startup", "prompt": "a private prompt", "cwd": dir})
			if err != nil {
				t.Fatal(err)
			}
			for _, event := range []string{"session-start", "codex-session-start"} {
				if out := hookOutput(t, event, string(payload)); !strings.Contains(out, "signed out") {
					t.Errorf("%s printed %q, want the notice", event, out)
				}
			}
			for _, event := range []string{"user-prompt-submit", "stop", "session-end", "codex-user-prompt-submit", "codex-stop", "codex-session-end"} {
				if out := hookOutput(t, event, string(payload)); out != "" {
					t.Errorf("%s printed %q", event, out)
				}
			}
			if n := gitCalls(); n != 0 {
				t.Errorf("signed-out hooks ran git %d times", n)
			}
		})
	}
	if losses, err := spool.ReadLosses(filepath.Join(testApp.stateDir, spool.Dir), time.Now()); err != nil || len(losses.Counts) != 0 {
		t.Errorf("losses = %+v (%v), want none", losses, err)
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
}

func TestACodexChildThreadIsNotToldAboutTheSignIn(t *testing.T) {
	t.Setenv("TERMA_COACH_HEADLESS", "1")
	root := collectedRepo(t)
	signOutHere(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	const child = "01a04490-7a2c-7b1e-8000-000000000002"
	rollout := filepath.Join(home, "sessions", "2026", "09", "16", "rollout-2026-09-16T10-00-00-"+child+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	overwrite(t, rollout, `{"type":"session_meta","payload":{"id":"`+child+`","source":{"subagent":{"thread_spawn":{"depth":1,"parent_thread_id":"01a04490-7a2c-7b1e-8000-000000000001"}}}}}`+"\n")
	payload, err := json.Marshal(map[string]string{"session_id": child, "source": "startup", "cwd": root, "transcript_path": rollout})
	if err != nil {
		t.Fatal(err)
	}
	if out := hookOutput(t, "codex-session-start", string(payload)); out != "" {
		t.Errorf("a child thread printed %q", out)
	}
}

func TestADamagedSignInIsNotQuoted(t *testing.T) {
	routedMachine(t, "alice", nil)
	overwrite(t, config.CredentialsPath(testApp.dir), `{"default": {"expires_at": "A-PRIVATE-VALUE"}}`)
	for _, command := range []string{"status", "doctor"} {
		out, err := runTerma(t, command)
		if err != nil {
			out += err.Error()
		}
		if strings.Contains(out, "A-PRIVATE-VALUE") {
			t.Errorf("%s quotes the damaged file:\n%s", command, out)
		}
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

func TestNoNoticeWhereAHeadlessRunCannotBeToldApart(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("command lines can be read here")
	}
	root := collectedRepo(t)
	signOutHere(t)
	payload, err := json.Marshal(map[string]string{"session_id": "thread-1", "source": "startup", "cwd": root})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"session-start", "codex-session-start"} {
		if out := hookOutput(t, event, string(payload)); out != "" {
			t.Errorf("%s printed %q", event, out)
		}
	}
}
