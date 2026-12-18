package codex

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

func codexCoachRun(t *testing.T, stateDir string, h func(context.Context, hookrun.Env) error, payload string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: stateDir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
	if err := h(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return ""
	}
	var got coachOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	return got.HookSpecificOutput.HookEventName + "|" + got.SystemMessage + "|" + got.HookSpecificOutput.AdditionalContext
}

func TestCodexCoachStartsAndNudgesAtTheToolCall(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	got := codexCoachRun(t, dir, sessionStart, `{"session_id":"s1","hook_event_name":"SessionStart","source":"compact"}`)
	if !strings.HasPrefix(got, "SessionStart||Terma coach v3 is on") || !strings.Contains(got, "AGENTS.md") {
		t.Fatalf("start = %q", got)
	}
	for _, cmd := range []string{"go test ./a", "go test ./b", "go test ./c"} {
		got = codexCoachRun(t, dir, postToolUse, `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"`+cmd+`"},"tool_response":{"exit_code":1,"output":"x"}}`)
	}
	if !strings.Contains(got, "PostToolUse|Terma coach: repeated tool failures — asked the agent to change approach (habit: @theo runs the narrowest test before saying done)|") || !strings.Contains(got, "Terma coach: `Bash` has failed 3 times") {
		t.Fatalf("third failure = %q", got)
	}
}

func TestCodexCoachSkipsSubagents(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := codexCoachRun(t, dir, sessionStart, `{"session_id":"s1","agent_id":"agent-1"}`); got != "" {
		t.Fatalf("subagent start = %q", got)
	}
}
