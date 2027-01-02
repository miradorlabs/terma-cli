//go:build unix

package relayexport

import (
	"os"
	"path/filepath"
	"testing"
)

func TestALinkWhoseTargetIsMissingIsNotTermas(t *testing.T) {
	link := filepath.Join(t.TempDir(), "terma.js")
	if owned, err := Owned(link); err != nil || !owned {
		t.Fatalf("Owned(nothing there) = %v, %v", owned, err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), link); err != nil {
		t.Fatal(err)
	}
	if owned, err := Owned(link); err != nil || owned {
		t.Errorf("Owned = %v, %v", owned, err)
	}
	if removed, err := RemoveOwn(link); err != nil || removed {
		t.Errorf("RemoveOwn = %v, %v", removed, err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Error(err)
	}
}
