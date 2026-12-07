package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestAntigravityHooksSwitchedOffInAReadOnlyFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	plan, err := planUserHooks(root, testCommand, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]json.RawMessage
	if err := json.Unmarshal([]byte(hookruntest.ReadFile(t, root, "hooks.json")), &doc); err != nil {
		t.Fatal(err)
	}
	doc["terma"]["enabled"] = json.RawMessage("false")
	data, _ := json.Marshal(doc)
	hookruntest.WriteFile(t, root, "hooks.json", string(data))
	path := filepath.Join(root, "hooks.json")
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })

	if plan, err := planUserHooks(root, testCommand, true); err != nil || plan.Empty() {
		t.Fatalf("switched-off hooks planned as in place: %+v, %v", plan, err)
	}
	if !config.PathReadOnly(path) {
		t.Fatal("a read-only hooks.json was not seen as read-only")
	}
	cfg, err := Agent{}.DeclarativeConfig(agents.DeclarativeRequest{Terma: "terma", Endpoint: "http://127.0.0.1:43180"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range cfg.Files {
		if strings.HasSuffix(f.Target, "/hooks.json") {
			if !strings.Contains(f.Note, `remove "enabled": false`) || strings.Contains(f.Content, `"enabled"`) {
				t.Fatalf("hooks.json note %q, content %s", f.Note, f.Content)
			}
			return
		}
	}
	t.Fatalf("no hooks.json in %+v", cfg.Files)
}
