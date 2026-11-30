//go:build unix

package hookrun

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneRetiresOrphanedLocks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Now()
	old := now.Add(-72 * time.Hour)
	cutoff := now.Add(-48 * time.Hour)

	touch := func(name string, at time.Time) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		return path
	}

	touch("finished.json", old)
	touch("finished.json.lock", old)
	touch("orphan.json.lock", old)
	touch("alive.json", now)
	touch("alive.json.lock", old)
	touch("starting.json.lock", now)
	held := touch("held.json.lock", old)
	unlock, err := LockEvidence(held)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(held, old, old); err != nil {
		t.Fatal(err)
	}

	touch("resumed.json", old)
	resumedLock := touch("resumed.json.lock", old)
	unlockResumed, err := LockEvidence(resumedLock)
	if err != nil {
		t.Fatal(err)
	}

	PruneState(dir, cutoff)
	unlock()
	unlockResumed()

	for name, want := range map[string]bool{
		"finished.json":      false,
		"finished.json.lock": false,
		"orphan.json.lock":   false,
		"alive.json":         true,
		"alive.json.lock":    true,
		"starting.json.lock": true,
		"held.json.lock":     true,
		"resumed.json":       true,
		"resumed.json.lock":  true,
	} {
		_, err := os.Lstat(filepath.Join(dir, name))
		if got := err == nil; got != want {
			t.Errorf("%s: present = %v, want %v", name, got, want)
		}
	}
}
