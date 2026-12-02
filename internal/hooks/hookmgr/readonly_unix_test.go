//go:build unix

package hookmgr

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestApplyReportsAReadOnlyHooksFileByItsLink(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	store := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "hooks.json"), []byte("{}\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(store, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(store, 0o755) })
	root := t.TempDir()
	if err := os.Symlink(filepath.Join(store, "hooks.json"), filepath.Join(root, "hooks.json")); err != nil {
		t.Fatal(err)
	}
	err := ApplyThroughLinks(root, Plan{Changes: []Change{{Path: "hooks.json", After: []byte("{\"hooks\":{}}\n")}}})
	ros, ok := config.ReadOnlyErrors(err)
	if !ok || ros[0].Path != filepath.Join(root, "hooks.json") {
		t.Fatalf("got %v, want read-only naming the link", err)
	}
}
