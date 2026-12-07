package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestSetupSaysWhereTheCredentialsAre(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	signInTo(t, gateway, orgA())
	tokens := func() bool {
		data, err := os.ReadFile(config.CredentialsPath(testApp.dir))
		return err == nil && strings.Contains(string(data), userTokenPrefix)
	}

	out, err := runTerma(t, "setup", "--harness", "codex", "--insecure-storage")
	if err != nil || !strings.Contains(out, "Credentials   in plain text in") || !strings.Contains(out, "(--insecure-storage)") || !tokens() {
		t.Fatalf("--insecure-storage: %v, tokens in the file %v\n%s", err, tokens(), out)
	}
	out, err = runTerma(t, "setup", "--harness", "codex")
	if err != nil || !strings.Contains(out, "Credentials   in the system keychain") || tokens() {
		t.Fatalf("setup must move the tokens back to the keychain: %v, tokens in the file %v\n%s", err, tokens(), out)
	}
	if file, _ := config.LoadFile(testApp.dir); file.InsecureStorage {
		t.Fatal("insecure_storage outlived a setup without the flag")
	}
}

func TestSetupWithoutAKeychainFallsBackToTheFile(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	secret.FailForTest(t, testApp.dir)
	signInTo(t, gateway, orgA())
	out, err := runTerma(t, "setup", "--harness", "codex")
	if err != nil || !strings.Contains(out, "! Credentials   in plain text in") || !strings.Contains(out, "no system keychain could be used") {
		t.Fatalf("setup must flag the plain-text fallback: %v\n%s", err, out)
	}
	if file, _ := config.LoadFile(testApp.dir); !file.InsecureStorage {
		t.Fatal("setup did not record the plain-text fallback")
	}
}

func TestSetupMovesProjectKeysToTheKeychain(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	signInTo(t, gateway, orgA())
	unlock := secret.FailForTest(t, testApp.dir)
	if err := keystore.Set(testApp.dir, "earlier-project", "ter_srv_0123456789abcdef", keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}
	unlock()
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(testApp.dir, "keys.json"))
	if err != nil || strings.Contains(string(data), "ter_srv_") {
		t.Fatalf("a project key stayed in plain text after setup: %v\n%s", err, data)
	}
	if key, err := keystore.Get(testApp.dir, "earlier-project"); err != nil || key != "ter_srv_0123456789abcdef" {
		t.Fatalf("keystore.Get = %q, %v", key, err)
	}
}

func TestSignOutWithALockedKeychain(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	signInTo(t, f, orgA())
	unlock := secret.FailForTest(t, testApp.dir)
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := testApp.signOut(cmd)
	if err == nil || !strings.Contains(err.Error(), "signed out, but") || !strings.Contains(out.String(), "could not read the session to revoke") {
		t.Fatalf("sign out = %v\n%s", err, &out)
	}
	unlock()
	if cred, err := auth.LoadIdentity(testApp.dir, config.DefaultProfile); !errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("the credential outlived sign-out: %+v, %v", cred, err)
	}
}

func TestARejectedSetupKeepsTheStorageChoice(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	if err := config.UpdateFile(testApp.dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--relay-service", "sometimes"); err == nil {
		t.Fatalf("--relay-service sometimes was accepted:\n%s", out)
	}
	if file, _ := config.LoadFile(testApp.dir); !file.InsecureStorage {
		t.Fatal("a rejected setup changed where secrets are kept")
	}
}

func TestAFailedSignInKeepsTheStorageChoice(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(""))
	if err := testApp.runSetup(cmd, setupFlags{harnesses: "codex", noBrowser: true, assumeYes: true, insecureStorage: true}); err == nil {
		t.Fatalf("setup with nobody to sign in succeeded:\n%s", &out)
	}
	if file, _ := config.LoadFile(testApp.dir); file.InsecureStorage {
		t.Fatal("a setup whose sign-in failed changed where secrets are kept")
	}
}

func TestALockedKeychainStopsSetupBeforeTheBrowser(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if auth.StoredInFile(testApp.dir, config.DefaultProfile) {
		t.Skip("no keychain to keep the tokens in")
	}
	secret.FailForTest(t, testApp.dir)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := testApp.reuseStoredSession(t.Context(), cfg, nil, nil); ok || !errors.Is(err, errKeychainLocked) ||
		!strings.Contains(err.Error(), "--insecure-storage") || !strings.Contains(err.Error(), "unlock") {
		t.Fatalf("reuse = %v, %v; want setup stopped with how to recover", ok, err)
	}
	if err := config.UpdateFile(testApp.dir, func(file *config.File) { file.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := testApp.reuseStoredSession(t.Context(), cfg, nil, nil); ok || err != nil {
		t.Fatalf("with --insecure-storage, reuse = %v, %v; want the browser opened", ok, err)
	}
}

func TestASlowKeychainSaysWhatItIsWaitingFor(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the wait hint is for Linux keychains")
	}
	app := &App{dir: t.TempDir(), keychainHintDelay: 20 * time.Millisecond}
	var out strings.Builder
	calls := 0
	err := app.withKeychainHint(&out, func() error { calls++; time.Sleep(200 * time.Millisecond); return errKeychainLocked })
	if !errors.Is(err, errKeychainLocked) || calls != 1 {
		t.Fatalf("withKeychainHint = %v after %d calls", err, calls)
	}
	if strings.Count(out.String(), "Waiting for the system keychain") != 1 || !strings.Contains(out.String(), "`terma setup --insecure-storage`") {
		t.Fatalf("slow keychain said %q", out.String())
	}

	out.Reset()
	if err := app.withKeychainHint(&out, func() error { return nil }); err != nil || out.Len() != 0 {
		t.Fatalf("a fast keychain said %q (%v)", out.String(), err)
	}
	slow := func() error { time.Sleep(100 * time.Millisecond); return nil }
	if err := app.withKeychainHint(nil, slow); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateFile(app.dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if err := app.withKeychainHint(&out, slow); err != nil || out.Len() != 0 {
		t.Fatalf("--insecure-storage said %q (%v)", out.String(), err)
	}
}
