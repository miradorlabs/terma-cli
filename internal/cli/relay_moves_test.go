package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

func TestRelayAddrWithHarnessRefusedOnlyWhenItMovesTheRelay(t *testing.T) {
	dir := relaySandbox(t)
	for _, f := range []string{claim.TokenPath(testApp.stateDir), filepath.Join(dir, daemon.AddrFile)} {
		_ = os.Remove(f)
	}
	if testApp.relayMoves("127.0.0.1:4320") {
		t.Fatal("a first setup has no relay to move")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim.TokenPath(testApp.stateDir), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, daemon.AddrFile), []byte("127.0.0.1:4320\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if testApp.relayMoves("127.0.0.1:4320") {
		t.Fatal("the relay's own address does not move it")
	}
	if !testApp.relayMoves("127.0.0.1:4321") {
		t.Fatal("another address moves the relay every agent uses")
	}
	out, err := runTerma(t, "setup", "--harness", "claude", "--relay-addr", "127.0.0.1:4321")
	if err == nil || !strings.Contains(err.Error()+out, "without --harness") {
		t.Fatalf("got %v %q, want the refusal", err, out)
	}
}
