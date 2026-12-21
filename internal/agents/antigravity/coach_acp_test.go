package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestAntigravityACPCoachCountsEachUserTurnOnce(t *testing.T) {
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	const id = "c5fa2d72-58b6-45c8-b60c-70d2e4448a0d"
	appData := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider), t3AppDataDir)
	db := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	for _, dir := range []string{filepath.Dir(db), filepath.Dir(transcript)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	hookruntest.CoachOn(t, stateDir)
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	run := func(h func(context.Context, hookrun.Env) error, body map[string]any) {
		t.Helper()
		body["conversationId"], body["workspacePaths"], body["transcriptPath"] = id, []string{root}, db
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: root, Policy: hookruntest.Admitting(root), Getenv: func(string) string { return "" },
			Stdin: bytes.NewReader(b), Stdout: &bytes.Buffer{}, Spool: sp, Version: "test"}
		if err := h(t.Context(), env); err != nil {
			t.Fatal(err)
		}
	}
	var lines []string
	add := func(step int, kind, content string) {
		t.Helper()
		lines = append(lines, fmt.Sprintf(`{"step_index":%d,"type":%q,"status":"DONE","created_at":"2026-11-28T10:%02d:00Z","content":%q}`, step, kind, step, content))
		if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(step int) {
		run(postToolUse, map[string]any{"stepIdx": step, "toolCall": map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": filepath.Join(root, "a.go"), "CodeContent": fmt.Sprint(step)}}})
	}
	want := func(turn, calls int) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(stateDir, "coach", "sessions", "antigravity~"+id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var st struct {
			Turn  int `json:"turn"`
			Calls int `json:"turn_calls"`
			Edits int `json:"turn_edits"`
		}
		if err := json.Unmarshal(data, &st); err != nil {
			t.Fatal(err)
		}
		if st.Turn != turn || st.Calls != calls || st.Edits != calls {
			t.Fatalf("turn %d with %d calls and %d edits, want turn %d with %d edits", st.Turn, st.Calls, st.Edits, turn, calls)
		}
	}

	run(preInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
	add(0, "USER_INPUT", "add a retry to the upload client")
	edit(1)
	want(1, 1)
	edit(2)
	want(1, 2)
	add(3, "PLANNER_RESPONSE", "done")
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
	want(1, 2)

	run(preInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1})
	add(4, "USER_INPUT", "now the download client")
	edit(5)
	want(2, 1)
	add(6, "PLANNER_RESPONSE", "done")
	run(postInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1})
	want(2, 1)
}
