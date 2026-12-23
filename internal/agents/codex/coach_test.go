package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const codexCore = "Terma coach v10 is observing"

func codexCoachEnv(t *testing.T, on bool) hookrun.Env {
	t.Helper()
	root, dir, sp := hookruntest.Project(t)
	if on {
		hookruntest.CoachOn(t, dir)
	}
	return hookrun.Env{StateDir: dir, Cwd: root, Spool: sp, Policy: hookruntest.Admitting(root), Getenv: interactiveCodex}
}

func interactiveCodex(k string) string {
	if k == coach.HeadlessEnv {
		return "1"
	}
	return ""
}

func codexCoachRun(t *testing.T, env hookrun.Env, h func(context.Context, hookrun.Env) error, payload string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env.Stdout, env.Stdin = out, strings.NewReader(payload)
	if err := h(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return ""
	}
	var got promptOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	return got.HookSpecificOutput.HookEventName + "|" + got.HookSpecificOutput.AdditionalContext
}

func TestCodexCoachDeliversTheCoreOnceAtSessionStart(t *testing.T) {
	env := codexCoachEnv(t, true)
	got := codexCoachRun(t, env, sessionStart, `{"session_id":"s1","hook_event_name":"SessionStart","source":"startup"}`)
	if !strings.HasPrefix(got, "SessionStart|"+codexCore) || !strings.Contains(got, "AGENTS.md") {
		t.Fatalf("start = %q", got)
	}
	if got := codexCoachRun(t, env, userPromptSubmit, `{"session_id":"s1","prompt":"fix the build"}`); strings.Contains(got, codexCore) {
		t.Fatalf("prompt after start delivered the core again: %q", got)
	}
}

func TestCodexCoachTakesTheCoreAtTheFirstPromptWithoutAStart(t *testing.T) {
	env := codexCoachEnv(t, true)
	if got := codexCoachRun(t, env, userPromptSubmit, `{"session_id":"s1","prompt":"fix the build"}`); !strings.HasPrefix(got, "UserPromptSubmit|"+codexCore) {
		t.Fatalf("first prompt = %q", got)
	}
	if got := codexCoachRun(t, env, userPromptSubmit, `{"session_id":"s1","prompt":"and the tests"}`); got != "" {
		t.Fatalf("second prompt = %q", got)
	}
}

func TestCodexCoachRedeliversTheCoreAfterCompaction(t *testing.T) {
	env := codexCoachEnv(t, true)
	codexCoachRun(t, env, sessionStart, `{"session_id":"s1","source":"startup"}`)
	if got := codexCoachRun(t, env, sessionStart, `{"session_id":"s1","source":"compact"}`); !strings.HasPrefix(got, "SessionStart|"+codexCore) {
		t.Fatalf("post-compaction start = %q", got)
	}
	if got := codexCoachRun(t, env, userPromptSubmit, `{"session_id":"s1","prompt":"go on"}`); got != "" {
		t.Fatalf("prompt after compaction start = %q", got)
	}
}

func TestCodexCoachOffDeliversNothing(t *testing.T) {
	env := codexCoachEnv(t, false)
	got := codexCoachRun(t, env, sessionStart, `{"session_id":"s1","source":"startup"}`)
	got += codexCoachRun(t, env, userPromptSubmit, `{"session_id":"s1","prompt":"fix the build"}`)
	if got != "" {
		t.Fatalf("coach off printed %q", got)
	}
}

func TestCodexCoachSkipsSubagents(t *testing.T) {
	env := codexCoachEnv(t, true)
	if got := codexCoachRun(t, env, sessionStart, `{"session_id":"s1","agent_id":"agent-1"}`); got != "" {
		t.Fatalf("subagent start = %q", got)
	}
}

func TestCodexExecRunsAreHeadless(t *testing.T) {
	for args, want := range map[string]bool{
		"codex exec fix the build": true,
		"codex e fix the build":    true,
		"codex":                    false,
		"codex resume":             false,
	} {
		if got := execRun(strings.Fields(args)); got != want {
			t.Errorf("execRun(%q) = %v, want %v", args, got, want)
		}
	}
}

func codexGuideAttrs(ev spool.Event) []any {
	return []any{ev.Attrs[semconv.TermaGuideIDKey], ev.Attrs[semconv.TermaGuideVersionKey], ev.Attrs[semconv.TermaGuideSourceKey]}
}

func TestCodexAssistantRepliesCarryTheDeliveredGuide(t *testing.T) {
	env := fundingEnv(t)
	routeCodex(t, &env)
	started := time.Date(2026, 9, 19, 18, 18, 38, 0, time.UTC)
	hookruntest.CoachOnSince(t, env.StateDir, started)
	env.Getenv, env.Now = interactiveCodex, started
	path := replyRollout(t, env.Cwd)
	if got := codexCoachRun(t, env, sessionStart, `{"session_id":"`+replySession+`","source":"startup","cwd":`+strings.TrimSpace(mustJSON(t, env.Cwd))+`}`); !strings.Contains(got, codexCore) {
		t.Fatalf("start = %q", got)
	}
	replies := stopCodex(t, env, path)
	if len(replies) == 0 {
		t.Fatal("no assistant replies spooled")
	}
	for _, ev := range replies {
		if got := codexGuideAttrs(ev); got[0] != "default" || got[1] != float64(10) || got[2] != "override" {
			t.Fatalf("reply guide = %v", got)
		}
	}
}

func TestCodexAssistantRepliesWithoutADeliveryCarryNoGuide(t *testing.T) {
	env := fundingEnv(t)
	routeCodex(t, &env)
	hookruntest.CoachOn(t, env.StateDir)
	replies := stopCodex(t, env, replyRollout(t, env.Cwd))
	if len(replies) == 0 {
		t.Fatal("no assistant replies spooled")
	}
	for _, ev := range replies {
		if got := codexGuideAttrs(ev); got[0] != nil || got[1] != nil || got[2] != nil {
			t.Fatalf("undelivered reply guide = %v", got)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCodexGuideReachesAnOpenSession(t *testing.T) {
	for event, handler := range map[string]func(context.Context, hookrun.Env) error{"UserPromptSubmit": userPromptSubmit, "PostToolUse": postToolUse} {
		t.Run(event, func(t *testing.T) {
			env := codexCoachEnv(t, false)
			hookruntest.GuideReachesAnOpenSession(t, env.StateDir, func() string {
				got := codexCoachRun(t, env, handler, `{"session_id":"s1","prompt":"go on","tool_name":"Bash","tool_input":{"command":"ls"}}`)
				text, named := strings.CutPrefix(got, event+"|")
				if got != "" && !named {
					t.Fatalf("output names another event: %q", got)
				}
				return text
			}, func() string {
				return codexCoachRun(t, env, handler, `{"session_id":"s1","agent_id":"agent-1","prompt":"go on","tool_name":"Bash","tool_input":{"command":"ls"}}`)
			})
		})
	}
}
