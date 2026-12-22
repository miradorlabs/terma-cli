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
	if !strings.HasPrefix(got, "SessionStart||Terma coach v8 is on") || !strings.Contains(got, "AGENTS.md") {
		t.Fatalf("start = %q", got)
	}
	for range 3 {
		got = codexCoachRun(t, env, postToolUse, `{"session_id":"s1","turn_id":"turn-1","tool_name":"Bash","tool_input":{"command":"go test ./a"},"tool_response":"FAIL\tpkg/a\n"}`)
	}
	if !strings.Contains(got, "PostToolUse|Terma coach: repeated call — asked the agent to step back|") || !strings.Contains(got, "the same `Bash` call has run 3 times in a row") {
		t.Fatalf("third call = %q", got)
	}
	evs := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent)
	if len(evs) != 2 || evs[1].SessionID != "s1" {
		t.Fatalf("nudges = %+v", evs)
	}
	attrs := evs[1].Attrs
	if attrs[semconv.GenAIMainAgentNameKey] != codexTool || attrs[semconv.TermaTurnIDKey] != "turn-1" || attrs[semconv.TermaHookEventKey] != "PostToolUse" ||
		attrs[semconv.TermaNudgeKindKey] != semconv.TermaNudgeKindLoop || attrs[semconv.TermaNudgeToolKey] != "Bash" || attrs[semconv.TermaNudgeCountKey] != float64(3) ||
		attrs[semconv.TermaGuideIDKey] != "default" || attrs[semconv.TermaGuideVersionKey] != float64(8) {
		t.Fatalf("unexpected loop attributes: %+v", attrs)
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

func TestCodexCoachCannotTellAFailedShellCommand(t *testing.T) {
	g := newCodexGolden(t)
	g.start()
	g.prompt("fix the failing package")
	var got string
	for _, pkg := range []string{"a", "b", "c"} {
		got += g.run(postToolUse, "PostToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": "call_" + pkg, "tool_input": map[string]any{"command": "go test ./" + pkg}, "tool_response": "FAIL\tpkg [build failed]\n"})
	}
	if strings.Contains(got, "has failed 3 times") {
		t.Fatalf("a plain-text response was read as a failure: %q", got)
	}
}
