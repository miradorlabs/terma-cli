package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSignOutLeavesNoCoachFolder(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	put(t, filepath.Join(testApp.stateDir, "coach", "server", "guide.json"), "{}")
	if out, err := runTerma(t, "teardown", "--yes", "--sign-out"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(testApp.stateDir, "coach")); !os.IsNotExist(err) {
		t.Errorf("teardown left the coach folder: %v", err)
	}
	if left := testApp.oldStateLeftovers(); len(left) > 0 {
		t.Errorf("doctor would call %v a previous terma's files", left)
	}
}
