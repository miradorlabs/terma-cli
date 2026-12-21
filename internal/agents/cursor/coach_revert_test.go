package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestCursorCoachNoticesAnEditChangedBackAndReapplied(t *testing.T) {
	for name, input := range map[string]func(string) any{
		"relative path": func(string) any { return map[string]any{"path": "a.go"} },
		"absolute path": func(root string) any { return map[string]any{"file_path": filepath.Join(root, "a.go")} },
	} {
		t.Run(name, func(t *testing.T) {
			dir, root := t.TempDir(), t.TempDir()
			hookruntest.CoachOn(t, dir)
			cursorCoachRun(t, dir, sessionStart, `{"conversation_id":"c1"}`)
			tool := "Write"
			edit := func(id, content string) string {
				if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				payload, err := json.Marshal(map[string]any{"conversation_id": "c1", "workspace_roots": []string{root}, "tool_name": tool, "tool_use_id": id, "tool_input": input(root)})
				if err != nil {
					t.Fatal(err)
				}
				return cursorCoachRun(t, dir, postToolUse, string(payload))
			}
			for i, content := range []string{"new", "old"} {
				if got := edit(string(rune('a'+i)), content); strings.Contains(got, "changed back") {
					t.Fatalf("edit %d nudged early: %q", i+1, got)
				}
			}
			if got := edit("c", "new"); !strings.Contains(got, "changed back") {
				t.Fatalf("the reapplied edit = %q", got)
			}
		})
	}
}
