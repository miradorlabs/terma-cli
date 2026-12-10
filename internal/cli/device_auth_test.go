package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func pasteSignIn(t *testing.T, pasted string) (*auth.Credential, string, error) {
	t.Helper()
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(pasted))
	cred, _, err := testApp.signIn(cmd, cfg, signInOptions{noBrowser: true, deviceAuth: true, pauseBeforeBrowser: true})
	return cred, out.String(), err
}

func TestDeviceAuthSignsInWithAPastedCode(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	f.grantLoopback("mir_cod_pasted", "u-1")

	cred, out, err := pasteSignIn(t, "mir_cod_pasted\n")
	if err != nil {
		t.Fatalf("sign-in: %v\n%s", err, out)
	}
	if !strings.Contains(out, "response_mode=code") || strings.Contains(out, "Press Enter to open your browser") {
		t.Fatalf("device auth should print a code-mode URL and open no browser:\n%s", out)
	}
	stored, err := auth.LoadCredential(testApp.dir, config.DefaultProfile)
	if err != nil || stored.SessionID != cred.SessionID || cred.UserID != "u-1" {
		t.Fatalf("the pasted code's session should be stored: cred %+v, stored %+v, %v", cred, stored, err)
	}
}

func TestDeviceAuthRefusesACodeTermaDoesNotKnow(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)

	if _, out, err := pasteSignIn(t, "mir_cod_wrong\n"); err == nil {
		t.Fatalf("an unknown code must not sign in:\n%s", out)
	}
	if _, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err == nil {
		t.Fatal("nothing should be stored after a refused code")
	}
}

func TestDeviceAuthAsksAgainAfterAMistypedCode(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	f.grantLoopback("K7M2XQ", "u-1")

	cred, out, err := pasteSignIn(t, "K7M2XO\nK7M2XQ\n")
	if err != nil || cred.UserID != "u-1" {
		t.Fatalf("a mistyped code should be asked for again: %+v, %v\n%s", cred, err, out)
	}
	if !strings.Contains(out, "That code was not accepted") {
		t.Fatalf("the refusal should be reported before asking again:\n%s", out)
	}
}

func TestSetupDeviceAuthSetsTheMachineUpFromAPastedCode(t *testing.T) {
	gateway := newFakeAuth(t)
	setupMachine(t, gateway)
	if err := auth.DeleteCredential(testApp.dir, config.DefaultProfile); err != nil {
		t.Fatal(err)
	}
	gateway.grantLoopback("mir_cod_pasted", "u-1")

	out, err := termaRun{stdin: strings.NewReader("mir_cod_pasted\n")}.combined(t, "setup", "--harness", "codex", "--yes", "--device-auth")
	if err != nil {
		t.Fatalf("setup --device-auth: %v\n%s", err, out)
	}
	if !strings.Contains(out, "response_mode=code") || !strings.Contains(out, "Enter the code the page shows") {
		t.Fatalf("--device-auth should print a code-mode URL and ask for the code:\n%s", out)
	}
	if stored, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != nil || !strings.HasPrefix(stored.SessionID, "s-granted-") {
		t.Fatalf("setup should store the session the pasted code bought: %+v, %v", stored, err)
	}
}
