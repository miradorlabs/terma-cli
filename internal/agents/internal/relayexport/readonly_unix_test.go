//go:build unix

package relayexport

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestOwnFilesKeepTheirSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "terma.ts")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("// Terma extension for OMP.\nold"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "agent", "extensions", "terma.ts")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := WriteOwn(link, []byte("// Terma extension for OMP.\nnew"), 0o644); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("WriteOwn replaced the symlink")
	}
	if data, _ := os.ReadFile(target); string(data) != "// Terma extension for OMP.\nnew" {
		t.Fatalf("target holds %q", data)
	}
	if err := os.Chmod(target, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveOwn(link); !config.IsReadOnly(err) {
		t.Fatalf("RemoveOwn of a link to a read-only file = %v", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatal("RemoveOwn removed a managed symlink")
	}
	extDir := filepath.Join(dir, "ext")
	if err := os.MkdirAll(filepath.Join(extDir, "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveOwn(extDir); err != nil || removed {
		t.Fatalf("RemoveOwn of a directory, which terma never writes there = %v, %v", removed, err)
	}
	if err := RemoveOwnDir(extDir, extDir); err != nil {
		t.Fatalf("RemoveOwnDir = %v", err)
	}
	if _, err := os.Stat(extDir); !os.IsNotExist(err) {
		t.Fatal("the directory survived")
	}
}
