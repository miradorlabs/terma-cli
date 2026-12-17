package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func geminiCoachRun(t *testing.T, dir string, h func(context.Context, hookrun.Env) error, payload string) (string, string) {
	t.Helper()
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
	if err := h(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return "", ""
	}
	var got coachOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	return got.HookSpecificOutput.HookEventName, got.HookSpecificOutput.AdditionalContext
}

func TestGeminiCoachStartPromptAndAfterTool(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if ev, got := geminiCoachRun(t, dir, sessionStart, `{"session_id":"g1"}`); ev != "SessionStart" || !strings.Contains(got, "GEMINI.md") {
		t.Fatalf("start = %s %q", ev, got)
	}
	if ev, _ := geminiCoachRun(t, dir, prompt, `{"session_id":"g1","prompt":"do the thing"}`); ev != "" {
		t.Fatalf("prompt repeated core: %s", ev)
	}
	var ev, got string
	for _, c := range []string{"a", "b", "c"} {
		ev, got = geminiCoachRun(t, dir, afterTool, `{"session_id":"g1","tool_name":"run_shell_command","tool_input":{"command":"npm test `+c+`"},"tool_response":{"error":"exit 1"}}`)
	}
	if ev != "AfterTool" || !strings.Contains(got, "`run_shell_command` has failed 3 times") {
		t.Fatalf("after tool = %s %q", ev, got)
	}
}
