//go:build unix

package cli

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func TestPrintConfigWithoutAHome(t *testing.T) {
	bin := termaBinary(t)
	run := func(env []string, args ...string) (string, string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append([]string{"PATH=/usr/bin:/bin", "TERMA_ENV=dev"}, env...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	want, stderr, err := run([]string{"HOME=" + t.TempDir()}, "setup", "--print-config", "-o", "json")
	if err != nil || stderr != "" || !strings.HasPrefix(want, "[") {
		t.Fatalf("with a home: %v, stderr %q", err, stderr)
	}
	for name, env := range map[string][]string{
		"no HOME":            nil,
		"a Nix build's HOME": {"HOME=/nonexistent/homeless-shelter"},
	} {
		got, stderr, err := run(env, "setup", "--print-config", "-o", "json")
		if err != nil || stderr != "" || got != want {
			t.Errorf("%s: %v, stderr %q, same output %v", name, err, stderr, got == want)
		}
	}
	for _, args := range [][]string{{"setup", "--print-config=false"}, {"relay", "setup"}, {"login"}, {"setup"}} {
		_, stderr, err := run(nil, args...)
		if err == nil || !strings.Contains(stderr, "HOME") {
			t.Errorf("%v without HOME: %v, stderr %q; want the directory error", args, err, stderr)
		}
	}
}
