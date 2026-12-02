//go:build unix

package antigravity

import (
	"errors"
	"os"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestAntigravityReadOnlyStatusLineLeavesNoRecord(t *testing.T) {
	a, path := statusLineHome(t)
	writeSettings(t, path, agySettings)
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	changed, err := a.InstallStatusLine()
	if changed || !config.IsReadOnly(err) || errors.Is(err, config.ErrStateWrite) {
		t.Fatalf("install over a read-only file = %v, %v; want read-only", changed, err)
	}
	if rec, err := a.statusLineRecord(path); err != nil || rec != nil {
		t.Fatalf("a failed install left its record: %+v, %v", rec, err)
	}
	if data, _ := os.ReadFile(path); string(data) != agySettings {
		t.Fatalf("read-only settings changed:\n%s", data)
	}
}
