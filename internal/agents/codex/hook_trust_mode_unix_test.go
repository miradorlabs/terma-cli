//go:build unix

package codex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestTrustRecordWriteFailureIsAStateWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	a, hooksFile, _ := approvalSandbox(t)
	setup := filepath.Join(a.ConfigDir, config.SetupDir)
	if err := os.MkdirAll(setup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(setup, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(setup, 0o700) })
	_, err := a.SyncHookTrust(hooksFile, testCommand, agents.TrustInstall)
	if !errors.Is(err, config.ErrStateWrite) || config.IsReadOnly(err) {
		t.Fatalf("no lock file: got %v, want a terma state write failure", err)
	}
	if err := os.Chmod(setup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(setup, codexTrustState+".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(setup, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err = a.SyncHookTrust(hooksFile, testCommand, agents.TrustInstall)
	if !errors.Is(err, config.ErrStateWrite) || config.IsReadOnly(err) {
		t.Fatalf("record save: got %v, want a terma state write failure", err)
	}
}
