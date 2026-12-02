//go:build unix

package cli

import (
	"bytes"
	"os/exec"
	"testing"
)

func TestRelayAuthHeaderNeedsOnlyAStateDir(t *testing.T) {
	bin := termaBinary(t)
	state := t.TempDir()
	writeRelayToken(t, state, "tok123")
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"state dir without HOME", []string{"TERMA_STATE_DIR=" + state}, `{"Authorization":"Bearer tok123"}` + "\n"},
		{"no directories at all", nil, "{}\n"},
		{"config dir only", []string{"XDG_CONFIG_HOME=" + t.TempDir()}, "{}\n"},
	} {
		for _, argv := range [][]string{{"relay", "auth-header", "--json"}, {"relay", "auth-header"}} {
			cmd := exec.Command(bin, argv...)
			cmd.Env = append([]string{"PATH=/usr/bin:/bin", "TERMA_ENV=dev"}, tc.env...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil || stdout.String() != tc.want || stderr.Len() > 0 {
				t.Errorf("%s %v: stdout %q, stderr %q, err %v; want %q", tc.name, argv, stdout.String(), stderr.String(), err, tc.want)
			}
		}
	}
}
