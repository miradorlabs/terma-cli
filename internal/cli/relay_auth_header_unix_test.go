//go:build unix

package cli

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func TestRelayAuthHeaderNeedsOnlyAStateDir(t *testing.T) {
	bin := termaBinary(t)
	state := t.TempDir()
	writeRelayToken(t, state, "tok123")
	unreadable := t.TempDir()
	writeRelayToken(t, unreadable, "tok123")
	if err := os.Chmod(filepath.Dir(claim.TokenPath(unreadable)), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(claim.TokenPath(unreadable)), 0o700) })
	if os.Geteuid() == 0 {
		t.Log("running as root: the unreadable-token case reads the token anyway, so it is skipped")
	}
	for _, tc := range []struct {
		name string
		env  []string
		want string
		code int
	}{
		{"state dir without HOME", []string{"TERMA_STATE_DIR=" + state}, `{"Authorization":"Bearer tok123"}` + "\n", 0},
		{"no token yet", []string{"TERMA_STATE_DIR=" + t.TempDir()}, "{}\n", 0},
		{"no directories at all", nil, "", 1},
		{"config dir only", []string{"XDG_CONFIG_HOME=" + t.TempDir()}, "", 1},
		{"unreadable token", []string{"TERMA_STATE_DIR=" + unreadable}, "", 1},
	} {
		if tc.name == "unreadable token" && os.Geteuid() == 0 {
			continue
		}
		for _, argv := range [][]string{{"relay", "auth-header", "--json"}, {"relay", "auth-header"}} {
			cmd := exec.Command(bin, argv...)
			cmd.Env = append([]string{"PATH=/usr/bin:/bin", "TERMA_ENV=dev"}, tc.env...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			code := 0
			if exit, ok := errors.AsType[*exec.ExitError](err); ok {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("%s %v: %v", tc.name, argv, err)
			}
			if code != tc.code || stdout.String() != tc.want || stderr.Len() > 0 {
				t.Errorf("%s %v: exit %d, stdout %q, stderr %q; want exit %d and %q", tc.name, argv, code, stdout.String(), stderr.String(), tc.code, tc.want)
			}
		}
	}
}

func TestWriteAuthHeaderFailsSilentlyOnAnUnreadableToken(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	state := t.TempDir()
	writeRelayToken(t, state, "tok123")
	if err := os.Chmod(claim.TokenPath(state), 0o000); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code, ok := exitCodeOf(writeAuthHeader(&out, state)); !ok || code != 1 || out.Len() > 0 {
		t.Fatalf("unreadable token: exit %d %v, stdout %q", code, ok, out.String())
	}
	if code, ok := exitCodeOf(writeAuthHeader(&out, "")); !ok || code != 1 || out.Len() > 0 {
		t.Fatalf("no state dir: exit %d %v, stdout %q", code, ok, out.String())
	}
	relaySandbox(t)
	writeRelayToken(t, testApp.stateDir, "tok123")
	if err := os.Chmod(claim.TokenPath(testApp.stateDir), 0o000); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := termaRun{}.exec(t, "relay", "auth-header", "--json")
	if code, ok := exitCodeOf(err); !ok || code != 1 || stdout != "" || stderr != "" {
		t.Fatalf("through the command: err %v, stdout %q, stderr %q", err, stdout, stderr)
	}
}
