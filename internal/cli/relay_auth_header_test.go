package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

func claudeRelayCredential(token string) string {
	if runtime.GOOS == "windows" {
		return token
	}
	return "relay auth-header --json"
}

func authHeader(t *testing.T, args ...string) string {
	t.Helper()
	for _, argv := range [][]string{{"relay", "auth-header", "--json"}, {"relay", "auth-header"}} {
		stdout, stderr, err := termaRun{}.exec(t, append(argv, args...)...)
		if err != nil || stderr != "" {
			t.Fatalf("%v: err %v, stderr %q", argv, err, stderr)
		}
		if argv[len(argv)-1] == "--json" {
			defer func(want string) {
				if stdout != want {
					t.Errorf("auth-header with and without --json differ: %q, %q", want, stdout)
				}
			}(stdout)
			continue
		}
		return stdout
	}
	return ""
}

func writeRelayToken(t *testing.T, stateDir, token string) {
	t.Helper()
	path := claim.TokenPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRelayAuthHeaderPrintsTheRelayTokenOrNothing(t *testing.T) {
	relaySandbox(t)
	if got := authHeader(t); got != "{}\n" {
		t.Fatalf("without a token = %q, want {}", got)
	}
	writeRelayToken(t, testApp.stateDir, "0123abcd\n")
	if got := authHeader(t); got != `{"Authorization":"Bearer 0123abcd"}`+"\n" {
		t.Fatalf("with a token = %q", got)
	}
	for _, bad := range []string{"", "  \n", "two words", "a/b", "tab\there", "nul\x00x"} {
		writeRelayToken(t, testApp.stateDir, bad)
		if got := authHeader(t); got != "{}\n" {
			t.Errorf("token %q = %q, want {}", bad, got)
		}
	}
	if err := os.Remove(claim.TokenPath(testApp.stateDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(testApp.stateDir, daemon.RetiredTokenFile), []byte(`{"token":"retired","account":"user:u-1","auth_url":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := authHeader(t); got != "{}\n" {
		t.Fatalf("with only a retired token = %q, want {}", got)
	}
	out, err := runTerma(t, "relay", "auth-header", "--help")
	if err != nil || !strings.Contains(out, "Usage:") {
		t.Fatalf("--help = %q, %v", out, err)
	}
}

func TestRelayAuthHeaderAfterTeardownAndSetup(t *testing.T) {
	relaySandbox(t)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	seedPolicyLogin(t, cfg.AuthURL)
	addr := freeAddr(t)
	setUp := func() string {
		t.Helper()
		if out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", addr, "--harness", "claude"); err != nil {
			t.Fatalf("relay setup: %v\n%s", err, out)
		}
		token, err := daemon.Token(testApp.stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if got := authHeader(t); got != `{"Authorization":"Bearer `+token+`"}`+"\n" {
			t.Fatalf("after setup = %q, want the relay token", got)
		}
		return token
	}
	tearDown := func() {
		t.Helper()
		if out, err := runTerma(t, "teardown", "--yes"); err != nil {
			t.Fatalf("teardown: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(testApp.stateDir, daemon.RetiredTokenFile)); err != nil {
			t.Fatalf("teardown kept no retired token: %v", err)
		}
		if got := authHeader(t); got != "{}\n" {
			t.Fatalf("after teardown = %q, want {}", got)
		}
	}

	first := setUp()
	tearDown()
	if again := setUp(); again != first {
		t.Fatal("the same sign-in did not get its token back after teardown")
	}
	tearDown()
	if err := saveSignIn(testApp.dir, &auth.Credential{AccessToken: "other-token", SessionID: "s-other", UserID: "u-2", AuthURL: cfg.AuthURL, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if other := setUp(); other == first {
		t.Fatal("another sign-in was handed the earlier sign-in's token")
	}
}
