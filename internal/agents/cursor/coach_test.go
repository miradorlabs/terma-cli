package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const cursorCore = "Terma coach v10 is observing"

func cursorCoachRun(t *testing.T, stateDir string, h func(context.Context, hookrun.Env) error, payload string) string {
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
	return got.AdditionalContext
}

const cursorRead = `{"conversation_id":"c1","tool_name":"Read"}`

func TestCursorCoachStartsAndRepeatsCoreOnceForTheDroppedStartBug(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := cursorCoachRun(t, dir, sessionStart, `{"conversation_id":"c1"}`); !strings.HasPrefix(got, cursorCore) {
		t.Fatalf("start = %q", got)
	}
	if got := cursorCoachRun(t, dir, postToolUse, cursorRead); !strings.HasPrefix(got, cursorCore) {
		t.Fatalf("first tool = %q", got)
	}
	if got := cursorCoachRun(t, dir, postToolUse, cursorRead) + cursorCoachRun(t, dir, postToolUseFailure, cursorRead); got != "" {
		t.Fatalf("later tools = %q", got)
	}
}

func TestCursorCoachTakesTheCoreAtTheFirstToolWithoutAStart(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := cursorCoachRun(t, dir, postToolUseFailure, cursorRead); !strings.HasPrefix(got, cursorCore) {
		t.Fatalf("first tool = %q", got)
	}
	if got := cursorCoachRun(t, dir, postToolUse, cursorRead); got != "" {
		t.Fatalf("second tool = %q", got)
	}
}

func TestCursorCoachRedeliversTheCoreAfterCompaction(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	cursorCoachRun(t, dir, sessionStart, `{"conversation_id":"c1"}`)
	cursorCoachRun(t, dir, postToolUse, cursorRead)
	if got := cursorCoachRun(t, dir, preCompact, `{"conversation_id":"c1"}`); got != "" {
		t.Fatalf("preCompact printed %q", got)
	}
	if got := cursorCoachRun(t, dir, postToolUse, cursorRead); !strings.HasPrefix(got, cursorCore) {
		t.Fatalf("after compaction = %q", got)
	}
	if got := cursorCoachRun(t, dir, postToolUse, cursorRead); got != "" {
		t.Fatalf("second tool after compaction = %q", got)
	}
}

func TestCursorCoachOffDeliversNothing(t *testing.T) {
	dir := t.TempDir()
	got := cursorCoachRun(t, dir, sessionStart, `{"conversation_id":"c1"}`)
	got += cursorCoachRun(t, dir, postToolUse, cursorRead)
	got += cursorCoachRun(t, dir, preCompact, `{"conversation_id":"c1"}`)
	got += cursorCoachRun(t, dir, postToolUse, cursorRead)
	if got != "" {
		t.Fatalf("coach off printed %q", got)
	}
}

func cursorResponseGuide(t *testing.T, deliver bool) []any {
	t.Helper()
	env := testEnv(t)
	hookruntest.CoachOnSince(t, env.StateDir, env.Now)
	if deliver {
		start := env
		out := &bytes.Buffer{}
		start.Getenv, start.Stdout, start.Stdin = func(string) string { return "" }, out, strings.NewReader(cursorPayload(t, env, "turn-a", nil))
		if err := sessionStart(context.Background(), start); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), cursorCore) {
			t.Fatalf("start = %q", out.String())
		}
	}
	cursorRun(t, env, "afterAgentResponse", "turn-a", map[string]any{"text": "Done.", "input_tokens": 10, "output_tokens": 2})
	for _, e := range cursorObservations(t, env.Spool) {
		if e.Attrs[semconv.TermaHookEventKey] == "afterAgentResponse" {
			return []any{e.Attrs[semconv.TermaGuideIDKey], e.Attrs[semconv.TermaGuideVersionKey], e.Attrs[semconv.TermaGuideSourceKey]}
		}
	}
	t.Fatal("no afterAgentResponse observation spooled")
	return nil
}

func TestCursorAgentResponsesCarryTheDeliveredGuide(t *testing.T) {
	if got := cursorResponseGuide(t, true); got[0] != "default" || got[1] != float64(10) || got[2] != "override" {
		t.Fatalf("response guide = %v", got)
	}
}

func TestCursorAgentResponsesWithoutADeliveryCarryNoGuide(t *testing.T) {
	if got := cursorResponseGuide(t, false); got[0] != nil || got[1] != nil || got[2] != nil {
		t.Fatalf("undelivered response guide = %v", got)
	}
}

func TestCursorGuideReachesAnOpenSessionAtTheNextToolResult(t *testing.T) {
	for name, handler := range map[string]func(context.Context, hookrun.Env) error{"success": postToolUse, "failure": postToolUseFailure} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			hookruntest.GuideReachesAnOpenSession(t, dir,
				func() string { return cursorCoachRun(t, dir, handler, cursorRead) },
				func() string {
					return cursorCoachRun(t, dir, handler, `{"parent_conversation_id":"c1","tool_name":"Read"}`)
				},
				func() string {
					return cursorCoachRun(t, dir, handler, `{"conversation_id":"c1","subagent_id":"c2","tool_name":"Read"}`)
				})
		})
	}
}
