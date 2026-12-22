package copilot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestCopilotCoachNoticesAnEditChangedBackAndReapplied(t *testing.T) {
	for name, input := range map[string]func(string) any{
		"relative path": func(string) any { return map[string]any{"filePath": "a.go"} },
		"absolute path": func(root string) any { return map[string]any{"filePath": filepath.Join(root, "a.go")} },
		"patch":         func(string) any { return "*** Begin Patch\n*** Update File: a.go\n@@\n-x\n+y\n*** End Patch" },
	} {
		t.Run(name, func(t *testing.T) {
			dir, root := t.TempDir(), t.TempDir()
			hookruntest.CoachOn(t, dir)
			copilotCoachRun(t, dir, sessionStart, `{"session_id":"p1"}`)
			tool := "replace_string_in_file"
			if name == "patch" {
				tool = "apply_patch"
			}
			edit := func(id, content string) string {
				if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				payload, err := json.Marshal(map[string]any{"session_id": "p1", "cwd": root, "tool_name": tool, "tool_use_id": id, "tool_input": input(root), "tool_result": map[string]any{"result_type": "success"}})
				if err != nil {
					t.Fatal(err)
				}
				return copilotCoachRun(t, dir, postToolUse, string(payload))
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
