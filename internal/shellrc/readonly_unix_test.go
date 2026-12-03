//go:build unix

package shellrc

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestALauncherWritesEveryWritableRCPastAReadOnlyOne(t *testing.T) {
	home := rcSandbox(t, "bash")
	bashrc := filepath.Join(home, ".bashrc")
	profile := filepath.Join(home, ".bash_profile")
	if err := os.WriteFile(bashrc, []byte("export EDITOR=vim\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, []byte("export PATH=$HOME/bin:$PATH\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := InstallLauncher("agentx")
	ros, ok := config.ReadOnlyErrors(err)
	if !ok || len(ros) != 1 || ros[0].Path != bashrc || !slices.Equal(changed, []string{profile}) {
		t.Fatalf("install = %v, %v; want .bash_profile written and .bashrc reported", changed, err)
	}
	if data, _ := os.ReadFile(bashrc); string(data) != "export EDITOR=vim\n" {
		t.Fatalf("read-only .bashrc changed:\n%s", data)
	}
}
