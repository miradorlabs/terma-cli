package claude

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

func TestHelperFilePathRejectsTraversal(t *testing.T) {
	t.Parallel()
	configDir := filepath.Join(t.TempDir(), "cfg")
	for _, id := range []string{
		"../../../../home/.zshenv",
		"../../../../../usr/local/bin/git",
		"..",
		"a/b",
		"/etc/passwd",
	} {
		t.Run(id, func(t *testing.T) {
			if _, err := harness.HelperFilePath(configDir, exporter{}, id); err == nil {
				t.Fatalf("expected %q to be rejected", id)
			}
		})
	}
}

func TestHelperFilePathStaysInHelpersDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "cfg")
	helpers := filepath.Join(dir, "helpers")
	for _, id := range []string{"770e8400-e29b-41d4-a716-446655440000", "proj_1", "a.b-c"} {
		p, err := harness.HelperFilePath(dir, exporter{}, id)
		if err != nil {
			t.Fatalf("%q: %v", id, err)
		}
		if filepath.Dir(p) != helpers {
			t.Fatalf("%q escaped: %s is not directly under %s", id, p, helpers)
		}
		if !strings.Contains(filepath.Base(p), id) {
			t.Fatalf("%q: expected the id in the file name, got %s", id, filepath.Base(p))
		}
	}
}
