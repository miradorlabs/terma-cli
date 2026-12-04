//go:build unix

package procinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirWriteDeniedUsesHandle(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	if denied, err := DirWriteDenied(nil); err == nil || denied {
		t.Fatalf("DirWriteDenied(nil) = (%v, %v), want (false, error)", denied, err)
	}

	dir := filepath.Join(t.TempDir(), "writable")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	if denied, err := DirWriteDenied(f); err != nil || denied {
		t.Fatalf("DirWriteDenied(0755) = (%v, %v), want (false, nil)", denied, err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	if denied, err := DirWriteDenied(f); err != nil || !denied {
		t.Fatalf("DirWriteDenied(0555) = (%v, %v), want (true, nil)", denied, err)
	}
}
