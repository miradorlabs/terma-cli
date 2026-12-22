package omp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestOMPCoachNoticesAnEditChangedBackAndReapplied(t *testing.T) {
	for name, path := range map[string]func(string) string{
		"relative path": func(string) string { return "a.go" },
		"absolute path": func(root string) string { return filepath.Join(root, "a.go") },
	} {
		t.Run(name, func(t *testing.T) {
			dir, root := t.TempDir(), t.TempDir()
			hookruntest.CoachOn(t, dir)
			edit := func(id int, content string) string {
				if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				out := &bytes.Buffer{}
				payload, err := json.Marshal(map[string]any{"session_id": "o1", "cwd": root, "tool": "edit", "tool_call_id": string(rune('a' + id)), "input": map[string]any{"path": path(root)}, "files": []string{path(root)}})
				if err != nil {
					t.Fatal(err)
				}
				env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: bytes.NewReader(payload)}
				if err := coachTool(t.Context(), env); err != nil {
					t.Fatal(err)
				}
				return out.String()
			}
			for i, content := range []string{"new", "old"} {
				if got := edit(i, content); strings.Contains(got, "changed back") {
					t.Fatalf("edit %d nudged early: %q", i+1, got)
				}
			}
			if got := edit(2, "new"); !strings.Contains(got, "changed back") {
				t.Fatalf("the reapplied edit = %q", got)
			}
		})
	}
}
