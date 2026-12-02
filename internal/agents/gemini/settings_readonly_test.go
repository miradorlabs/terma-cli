//go:build unix

package gemini

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestReadOnlyRelaySettingsAreReported(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_CLI_HOME", home)
	t.Setenv("HOME", home)
	settings, err := settingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"theme":"dark"}`), 0o444); err != nil {
		t.Fatal(err)
	}
	_, _, err = connectRelay("http://127.0.0.1:43180/tok", []string{"terma", "hook"})
	if ros, ok := config.ReadOnlyErrors(err); !ok || ros[0].Path != settings {
		t.Fatalf("got %v, want read-only naming %s", err, settings)
	}
	if data, _ := os.ReadFile(settings); string(data) != `{"theme":"dark"}` {
		t.Fatalf("read-only settings changed:\n%s", data)
	}
}
