package cli

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func nateTestEnvironment(t *testing.T) (home, configDir, stateDir, workspace string) {
	t.Helper()
	home = t.TempDir()
	configDir = filepath.Join(home, ".config", "terma")
	stateDir = filepath.Join(home, ".local", "state", "terma")
	workspace = t.TempDir()
	t.Chdir(workspace)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	useDirs(t, configDir, stateDir)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	return home, configDir, stateDir, workspace
}

func stubNateBinary(t *testing.T, path string) {
	t.Helper()
	oldCandidates, oldRemove := testApp.nateBinaryCandidates, testApp.nateRemoveBinary
	testApp.nateBinaryCandidates = func() []string { return []string{path} }
	testApp.nateRemoveBinary = removeNateBinary
	t.Cleanup(func() {
		testApp.nateBinaryCandidates, testApp.nateRemoveBinary = oldCandidates, oldRemove
	})
}

func TestNateRequiresExplicitConfirmationWithoutATerminal(t *testing.T) {
	_, configDir, _, _ := nateTestEnvironment(t)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(configDir, "keep-until-confirmed")
	if err := os.WriteFile(marker, []byte("present"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runTerma(t, "nate")
	if err == nil || !strings.Contains(err.Error(), "Are you sure you want to do this? It will remove everything related to Terma on this machine.") {
		t.Fatalf("nate without confirmation = %v, output %q", err, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("nate changed state before confirmation: %v", err)
	}
}

func TestNateRemovesMachineStateAndBinaryButNotTheRepository(t *testing.T) {
	home, configDir, stateDir, workspace := nateTestEnvironment(t)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "credentials.json"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, spool.Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".terma"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".terma", "settings.json"), []byte(`{"version":1,"project":{"id":"p"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(home, "bin", "terma")
	if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubNateBinary(t, binary)

	out, err := runTerma(t, "nate", "--yes")
	if err != nil {
		t.Fatalf("nate: %v\n%s", err, out)
	}
	for _, path := range []string{configDir, stateDir, binary} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s survived nate: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(workspace, ".terma", "settings.json")); err != nil {
		t.Errorf("nate removed a file in the repository: %v", err)
	}
	if !strings.Contains(out, "Terma has been removed") {
		t.Fatalf("missing completion message:\n%s", out)
	}
}

func TestNateKeepsRecoveryStateWhenRestorationFails(t *testing.T) {
	home, configDir, _, _ := nateTestEnvironment(t)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(configDir, "journal")
	if err := os.WriteFile(marker, []byte("needed to recover"), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeSettings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudeSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSettings, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(home, "bin", "terma")
	stubNateBinary(t, binary)

	out, err := runTerma(t, "nate", "--yes")
	if err == nil || !strings.Contains(err.Error(), "restore Claude Code") {
		t.Fatalf("nate with unreadable managed config = %v, output %q", err, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("recovery state was deleted after restoration failed: %v", err)
	}
}

func TestNateRevokesActiveSessionBeforeRemovingConfig(t *testing.T) {
	f := newFakeAuth(t)
	home, configDir, stateDir, _ := nateTestEnvironment(t)
	t.Setenv("TERMA_API_URL", f.srv.URL)
	t.Setenv("TERMA_AUTH_URL", f.srv.URL)
	t.Setenv("TERMA_APP_URL", f.srv.URL)
	t.Setenv("TERMA_OTLP_URL", f.srv.URL)
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_ENV", "")
	t.Setenv("TERMA_PROFILE", "")

	cred := storedSession(f)
	if err := saveSignIn(configDir, cred); err != nil {
		t.Fatal(err)
	}
	stubNateBinary(t, filepath.Join(home, "bin", "terma"))

	out, err := runTerma(t, "nate", "--yes")
	if err != nil {
		t.Fatalf("nate: %v\n%s", err, out)
	}
	if got := f.revokedTokens(); len(got) != 1 || got[0] != cred.RefreshToken {
		t.Fatalf("revoked tokens = %v, want [%q]", got, cred.RefreshToken)
	}
	if !strings.Contains(out, "Signed out.") || !strings.Contains(out, "Terma has been removed") {
		t.Fatalf("unexpected nate output:\n%s", out)
	}
	for _, dir := range []string{configDir, stateDir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s survived nate: %v", dir, err)
		}
	}
	if _, err := secret.Get(configDir, "user-credential/"+config.DefaultProfile); !errors.Is(err, secret.ErrNotFound) {
		t.Fatalf("keychain item survived nate: %v", err)
	}
}

func TestNateContinuesWhenRevokeServerIsUnreachable(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	home, configDir, stateDir, _ := nateTestEnvironment(t)
	t.Setenv("TERMA_API_URL", deadURL)
	t.Setenv("TERMA_AUTH_URL", deadURL)
	t.Setenv("TERMA_APP_URL", deadURL)
	t.Setenv("TERMA_OTLP_URL", deadURL)
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_ENV", "")
	t.Setenv("TERMA_PROFILE", "")

	cred := &auth.Credential{
		AccessToken:  "access-offline",
		RefreshToken: "refresh-offline",
		ExpiresAt:    time.Now().Add(time.Hour),
		SessionID:    "s-offline",
		AuthURL:      deadURL,
		UserID:       "u-1",
	}
	if err := saveSignIn(configDir, cred); err != nil {
		t.Fatal(err)
	}
	stubNateBinary(t, filepath.Join(home, "bin", "terma"))

	out, err := runTerma(t, "nate", "--yes")
	if err != nil {
		t.Fatalf("nate with unreachable server failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Note: could not revoke the session server-side") {
		t.Fatalf("expected unreachable-server note in output:\n%s", out)
	}
	if !strings.Contains(out, "Terma has been removed") {
		t.Fatalf("missing completion message:\n%s", out)
	}
	for _, dir := range []string{configDir, stateDir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s survived nate: %v", dir, err)
		}
	}
}

func TestNateBoundsRevokeTimeoutWhenServerHangs(t *testing.T) {
	release := make(chan struct{})
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		hanging.Close()
	})

	prevTimeout := testApp.nateSignOutTimeout
	testApp.nateSignOutTimeout = 150 * time.Millisecond
	t.Cleanup(func() { testApp.nateSignOutTimeout = prevTimeout })

	home, configDir, stateDir, _ := nateTestEnvironment(t)
	t.Setenv("TERMA_API_URL", hanging.URL)
	t.Setenv("TERMA_AUTH_URL", hanging.URL)
	t.Setenv("TERMA_APP_URL", hanging.URL)
	t.Setenv("TERMA_OTLP_URL", hanging.URL)
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_ENV", "")
	t.Setenv("TERMA_PROFILE", "")

	cred := &auth.Credential{
		AccessToken:  "access-hang",
		RefreshToken: "refresh-hang",
		ExpiresAt:    time.Now().Add(time.Hour),
		SessionID:    "s-hang",
		AuthURL:      hanging.URL,
		UserID:       "u-1",
	}
	if err := saveSignIn(configDir, cred); err != nil {
		t.Fatal(err)
	}
	stubNateBinary(t, filepath.Join(home, "bin", "terma"))

	start := time.Now()
	out, err := runTerma(t, "nate", "--yes")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("nate with hanging server failed: %v\n%s", err, out)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("nate blocked for %v past the bounded sign-out timeout", elapsed)
	}
	if !strings.Contains(out, "Note: could not revoke the session server-side") {
		t.Fatalf("expected timeout note in output:\n%s", out)
	}
	for _, dir := range []string{configDir, stateDir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s survived nate: %v", dir, err)
		}
	}
}

func TestNateRevokesMultipleProfilesConcurrentlyWhenOneHangs(t *testing.T) {
	release := make(chan struct{})
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		hanging.Close()
	})
	reachable := newFakeAuth(t)

	prevTimeout := testApp.nateSignOutTimeout
	testApp.nateSignOutTimeout = 150 * time.Millisecond
	t.Cleanup(func() { testApp.nateSignOutTimeout = prevTimeout })

	home, configDir, stateDir, _ := nateTestEnvironment(t)
	t.Setenv("TERMA_API_URL", "")
	t.Setenv("TERMA_AUTH_URL", "")
	t.Setenv("TERMA_APP_URL", "")
	t.Setenv("TERMA_OTLP_URL", "")
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_ENV", "")
	t.Setenv("TERMA_PROFILE", "")

	if err := config.UpdateProfile(configDir, "alpha", func(p *config.Profile) {
		p.AuthURL = hanging.URL
	}); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(configDir, "beta", func(p *config.Profile) {
		p.AuthURL = reachable.srv.URL
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SaveCredential(configDir, "alpha", &auth.Credential{
		AccessToken:  "access-alpha",
		RefreshToken: "refresh-alpha",
		ExpiresAt:    time.Now().Add(time.Hour),
		SessionID:    "s-alpha",
		AuthURL:      hanging.URL,
		UserID:       "u-1",
	}); err != nil {
		t.Fatal(err)
	}
	betaCred := storedSession(reachable)
	if _, err := auth.SaveCredential(configDir, "beta", betaCred); err != nil {
		t.Fatal(err)
	}
	stubNateBinary(t, filepath.Join(home, "bin", "terma"))

	start := time.Now()
	out, err := runTerma(t, "nate", "--yes")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("nate multi-profile failed: %v\n%s", err, out)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("nate multi-profile blocked for %v", elapsed)
	}
	if got := reachable.revokedTokens(); len(got) != 1 || got[0] != betaCred.RefreshToken {
		t.Fatalf("reachable profile revoked tokens = %v, want [%q]", got, betaCred.RefreshToken)
	}
	if !strings.Contains(out, "Note: could not revoke the session server-side") || !strings.Contains(out, "Signed out.") {
		t.Fatalf("unexpected multi-profile nate output:\n%s", out)
	}
	for _, dir := range []string{configDir, stateDir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s survived nate: %v", dir, err)
		}
	}
}

func TestNateBoundsTimeoutWhenCredentialLockIsHeld(t *testing.T) {
	f := newFakeAuth(t)
	_, configDir, _, _ := nateTestEnvironment(t)
	t.Setenv("TERMA_API_URL", f.srv.URL)
	t.Setenv("TERMA_AUTH_URL", f.srv.URL)
	t.Setenv("TERMA_APP_URL", f.srv.URL)
	t.Setenv("TERMA_OTLP_URL", f.srv.URL)
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_ENV", "")
	t.Setenv("TERMA_PROFILE", "")

	if err := saveSignIn(configDir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	unlock, err := flock.Lock(context.Background(), config.CredentialsPath(configDir)+".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	prevTimeout := testApp.nateSignOutTimeout
	testApp.nateSignOutTimeout = 150 * time.Millisecond
	t.Cleanup(func() { testApp.nateSignOutTimeout = prevTimeout })

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	start := time.Now()
	testApp.nateSignOut(cmd)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("nateSignOut with held credential lock blocked for %v", elapsed)
	}
	if !strings.Contains(out.String(), "Note: could not read the session to revoke it server-side") {
		t.Fatalf("expected lock-timeout note in output:\n%s", out.String())
	}
}

func TestNateContinuesWhenCredentialsFileIsCorrupt(t *testing.T) {
	home, configDir, stateDir, _ := nateTestEnvironment(t)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.CredentialsPath(configDir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	stubNateBinary(t, filepath.Join(home, "bin", "terma"))

	out, err := runTerma(t, "nate", "--yes")
	if err != nil {
		t.Fatalf("nate with corrupt user-credentials.json failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Note: could not read stored credentials to sign out") {
		t.Fatalf("expected corrupt credentials note in output:\n%s", out)
	}
	for _, dir := range []string{configDir, stateDir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s survived nate: %v", dir, err)
		}
	}
}

func TestNateSucceedsWithAPIKeySet(t *testing.T) {
	home, configDir, stateDir, _ := nateTestEnvironment(t)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERMA_API_KEY", "ter_srv_0123456789abcdef")
	stubNateBinary(t, filepath.Join(home, "bin", "terma"))

	out, err := runTerma(t, "nate", "--yes")
	if err != nil {
		t.Fatalf("nate with TERMA_API_KEY: %v\n%s", err, out)
	}
	for _, dir := range []string{configDir, stateDir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s survived nate: %v", dir, err)
		}
	}
}

func TestRemoveTermaDirRefusesHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := removeTermaDir(home); err == nil {
		t.Fatal("home directory was accepted as a Terma directory")
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("home directory was removed: %v", err)
	}
}
