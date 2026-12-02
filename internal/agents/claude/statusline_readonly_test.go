//go:build unix

package claude

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestReadOnlyStatusLineLeavesNoRecord(t *testing.T) {
	c, path := claudeIn(t, `{"statusLine":{"type":"command","command":"my-line"}}`)
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	changed, err := c.InstallStatusLine()
	if changed || !config.IsReadOnly(err) || errors.Is(err, config.ErrStateWrite) {
		t.Fatalf("install over a read-only file = %v, %v; want read-only", changed, err)
	}
	if rec, err := loadStatusLineRecord(c.dir, path); err != nil || rec != nil {
		t.Fatalf("a failed install left its record: %+v, %v", rec, err)
	}
}

func TestStatusLineRecordFailureIsAStateWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	c, _ := claudeIn(t, `{}`)
	record := statusLineRecordPath(c.dir)
	dir := filepath.Dir(record)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := c.InstallStatusLine(); !errors.Is(err, config.ErrStateWrite) {
		t.Fatalf("got %v, want a terma state write failure", err)
	}
}

func TestAReadOnlyHookRefreshReportsNoChange(t *testing.T) {
	_, path := claudeIn(t, `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"[ -x '/usr/local/bin/terma' ] && '/usr/local/bin/terma' hook --user old-event || true"}]}]}}`)
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	changed, err := refreshUserHooks(path)
	if changed || !config.IsReadOnly(err) {
		t.Fatalf("refresh of a read-only stale hook = %v, %v; want no change and read-only", changed, err)
	}
}
