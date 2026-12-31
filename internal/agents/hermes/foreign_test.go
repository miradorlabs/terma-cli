package hermes

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSomethingElseAtThePluginPathIsLeftAlone(t *testing.T) {
	for name, put := range map[string]func(dir string) error{
		"a file for the folder": func(dir string) error { return os.WriteFile(dir, []byte("mine"), 0o600) },
		"a folder for the file": func(dir string) error { return os.MkdirAll(filepath.Join(dir, "__init__.py"), 0o755) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HERMES_HOME", t.TempDir())
			dir, err := pluginDir()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := put(dir); err != nil {
				t.Fatal(err)
			}
			if _, changed, err := (Agent{}).RefreshMachine(); err != nil || changed {
				t.Errorf("RefreshMachine = (%v, %v)", changed, err)
			}
			if _, err := (Agent{}).UnconfigureRelay(t.Context(), ""); err != nil {
				t.Errorf("UnconfigureRelay: %v", err)
			}
			if _, err := os.Lstat(dir); err != nil {
				t.Errorf("it was removed: %v", err)
			}
		})
	}
}
