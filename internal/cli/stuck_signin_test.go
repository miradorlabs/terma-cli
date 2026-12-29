package cli

import (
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

func TestASignInThatCanStillRefreshIsNotCalledInterrupted(t *testing.T) {
	for name, tc := range map[string]struct {
		expired, inDoubt time.Duration
		markedToken      string
	}{
		"sent just now":                {expired: time.Hour, inDoubt: time.Second},
		"the access token is valid":    {expired: -30 * time.Minute, inDoubt: time.Hour},
		"the mark is an older token's": {expired: time.Hour, inDoubt: time.Hour, markedToken: "hash of an older token"},
	} {
		t.Run(name, func(t *testing.T) {
			interruptedSignIn(t, tc.expired, tc.inDoubt)
			if tc.markedToken != "" {
				cred, err := auth.LoadCredential(testApp.dir, config.DefaultProfile)
				if err != nil {
					t.Fatal(err)
				}
				cred.RefreshInDoubtFor = tc.markedToken
				if err := saveSignIn(testApp.dir, cred); err != nil {
					t.Fatal(err)
				}
			}
			for _, command := range []string{"status", "doctor"} {
				if out, _ := runTerma(t, command); strings.Contains(out, "interrupted") {
					t.Errorf("%s:\n%s", command, out)
				}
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
