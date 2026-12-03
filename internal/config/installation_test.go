package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallationIDIsStoredOnlyWhenKept(t *testing.T) {
	dir := t.TempDir()
	id, err := PendingInstallationID(dir)
	if err != nil || !installationIDPattern.MatchString(id) {
		t.Fatalf("PendingInstallationID = %q, %v", id, err)
	}
	if _, err := os.Stat(filepath.Join(dir, installationIDFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a pending installation id was written: %v", err)
	}
	if err := KeepInstallationID(dir, id); err != nil {
		t.Fatal(err)
	}
	if again, err := PendingInstallationID(dir); err != nil || again != id {
		t.Fatalf("PendingInstallationID after keeping = %q, %v; want %q", again, err, id)
	}
	other, _ := newUUID()
	if err := KeepInstallationID(dir, other); !errors.Is(err, ErrInstallationChanged) {
		t.Fatalf("keeping a second id = %v, want ErrInstallationChanged", err)
	}
	if StoredInstallationID(dir) != id {
		t.Fatalf("the stored id changed to %q", StoredInstallationID(dir))
	}
}
