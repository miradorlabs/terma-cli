package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func codexCoachRun(t *testing.T, env hookrun.Env, h func(context.Context, hookrun.Env) error, payload string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env.Stdout, env.Stdin, env.Now = out, strings.NewReader(payload), time.Now()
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
	root, dir, sp := hookruntest.Project(t)
	hookruntest.CoachOn(t, dir)
	env := hookrun.Env{StateDir: dir, Cwd: root, Spool: sp, Policy: hookruntest.Admitting(root), Getenv: func(string) string { return "" }}
	env.Agents, env.ConsentForTool = []string{name}, agents.New(Agent{}).ConsentForTool
	got := codexCoachRun(t, env, sessionStart, `{"session_id":"s1","hook_event_name":"SessionStart","source":"compact"}`)
	if !strings.HasPrefix(got, "SessionStart||Terma coach v4 is on") || !strings.Contains(got, "AGENTS.md") {
		t.Fatalf("start = %q", got)
	}
	for _, cmd := range []string{"go test ./a", "go test ./b", "go test ./c"} {
		got = codexCoachRun(t, env, postToolUse, `{"session_id":"s1","turn_id":"turn-1","tool_name":"Bash","tool_input":{"command":"`+cmd+`"},"tool_response":{"exit_code":1,"output":"x"}}`)
	}
	if !strings.Contains(got, "PostToolUse|Terma coach: repeated tool failures — asked the agent to change approach (habit: @theo runs the narrowest test before saying done)|") || !strings.Contains(got, "Terma coach: `Bash` has failed 3 times") {
		t.Fatalf("third failure = %q", got)
	}
	evs := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent)
	if len(evs) != 3 || evs[2].SessionID != "s1" {
		t.Fatalf("nudges = %+v", evs)
	}
	attrs := evs[2].Attrs
	if attrs[semconv.GenAIMainAgentNameKey] != codexTool || attrs[semconv.TermaTurnIDKey] != "turn-1" || attrs[semconv.TermaHookEventKey] != "PostToolUse" ||
		attrs[semconv.TermaNudgeKindKey] != semconv.TermaNudgeKindFail || attrs[semconv.TermaNudgeToolKey] != "Bash" || attrs[semconv.TermaNudgeCountKey] != float64(3) ||
		attrs[semconv.TermaNudgeTextKey] != strings.SplitN(got, "|", 3)[2] || attrs[semconv.TermaGuideIDKey] != "default" || attrs[semconv.TermaGuideVersionKey] != float64(4) {
		t.Fatalf("unexpected failure attributes: %+v", attrs)
	}
}

func TestCodexCoachSkipsSubagents(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	hookruntest.CoachOn(t, dir)
	env := hookrun.Env{StateDir: dir, Cwd: root, Spool: sp, Policy: hookruntest.Admitting(root), Getenv: func(string) string { return "" }}
	if got := codexCoachRun(t, env, sessionStart, `{"session_id":"s1","agent_id":"agent-1"}`); got != "" {
		t.Fatalf("subagent start = %q", got)
	}
	if events := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent); len(events) != 0 {
		t.Fatal("subagent start spooled a nudge")
	}
}
