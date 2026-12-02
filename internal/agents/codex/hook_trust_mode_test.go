package codex

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func TestWithdrawnHooksStayWithdrawnAfterRefresh(t *testing.T) {
	a, hooksFile, configPath := approvalSandbox(t)
	if done, err := a.SyncHookTrust(hooksFile, testCommand, agents.TrustInstall); err != nil || done.Approved == 0 {
		t.Fatalf("install: %+v, %v", done, err)
	}
	if err := os.Chmod(hooksFile, 0o444); err != nil {
		t.Fatal(err)
	}
	done, err := a.SyncHookTrust(hooksFile, testCommand, agents.TrustWithdraw)
	if err != nil || done.Withdrawn != len(codexHooks) {
		t.Fatalf("withdraw with the hooks file left in place: %+v, %v", done, err)
	}
	if got := read(t, configPath); got != userConfig {
		t.Fatalf("withdrawal left more or less than the developer's config:\n%s", got)
	}
	done, err = a.SyncHookTrust(hooksFile, testCommand, agents.TrustRefresh)
	if err != nil || done.Approved != 0 {
		t.Fatalf("refresh re-approved withdrawn hooks: %+v, %v", done, err)
	}
	if got := read(t, configPath); got != userConfig {
		t.Fatalf("refresh changed the config:\n%s", got)
	}
}

func TestRefreshKeepsApprovalsTermaRecorded(t *testing.T) {
	a, hooksFile, configPath := approvalSandbox(t)
	if _, err := a.SyncHookTrust(hooksFile, testCommand, agents.TrustInstall); err != nil {
		t.Fatal(err)
	}
	before := read(t, configPath)
	other := func(event string) string { return strings.Replace(testCommand(event), "terma", "terma2", 1) }
	plan, err := planUserHooks(filepath.Dir(hooksFile), other, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(filepath.Dir(hooksFile), plan); err != nil {
		t.Fatal(err)
	}
	done, err := a.SyncHookTrust(hooksFile, other, agents.TrustRefresh)
	if err != nil || done.Approved == 0 {
		t.Fatalf("refresh of recorded approvals: %+v, %v", done, err)
	}
	if read(t, configPath) == before {
		t.Fatal("refresh left the stale hashes")
	}
}

func TestWithdrawSkipsAHooksFileItCannotRead(t *testing.T) {
	a, hooksFile, configPath := approvalSandbox(t)
	if _, err := a.SyncHookTrust(hooksFile, testCommand, agents.TrustInstall); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksFile, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if done, err := a.SyncHookTrust(hooksFile, testCommand, agents.TrustWithdraw); err != nil || done.Withdrawn != len(codexHooks) {
		t.Fatalf("withdraw with a corrupt hooks file: %+v, %v", done, err)
	}
	if got := read(t, configPath); got != userConfig {
		t.Fatalf("config after withdrawal:\n%s", got)
	}
}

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
