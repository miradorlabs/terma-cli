package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/coach"
)

func TestAntigravityEditIsFingerprintedFromTheWorkspace(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.go")
	if err := os.WriteFile(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"a.go", path} {
		payload, err := json.Marshal(map[string]any{"toolCall": map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": target}}})
		if err != nil {
			t.Fatal(err)
		}
		var in antigravityHookInput
		if err := json.Unmarshal(payload, &in); err != nil {
			t.Fatal(err)
		}
		c := observedCall(&in, root)
		if c.Shape != path || c.Result == "" || c.Result != coach.FileDigest(path) {
			t.Errorf("%s: shape %q, result %q", target, c.Shape, c.Result)
		}
	}
}
