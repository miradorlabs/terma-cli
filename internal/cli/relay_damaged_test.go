package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

func TestSetupRepairsADamagedRelayAddress(t *testing.T) {
	for _, damaged := range []string{"{not json", "0.0.0.0:43180", "127.0.0.1"} {
		t.Run(damaged, func(t *testing.T) {
			setupMachine(t, newFakeAuth(t))
			if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
				t.Fatalf("setup: %v\n%s", err, out)
			}
			path := filepath.Join(claim.Dir(testApp.stateDir), daemon.AddrFile)
			put(t, path, damaged+"\n")
			out, err := runTerma(t, "setup", "--harness", "codex")
			if err != nil {
				t.Fatalf("setup with a damaged address: %v\n%s", err, out)
			}
			if !strings.Contains(out, "saved address was damaged") {
				t.Errorf("setup did not say it replaced the address:\n%s", out)
			}
			if data, _ := os.ReadFile(path); strings.TrimSpace(string(data)) != claim.DefaultAddr {
				t.Errorf("setup left the address %q", data)
			}
			if data, _ := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")); !strings.Contains(string(data), "http://"+claim.DefaultAddr) {
				t.Errorf("Codex is not pointed at the relay:\n%s", data)
			}
		})
	}
}
