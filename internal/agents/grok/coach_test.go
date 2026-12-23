package grok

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

const grokCoachGuide = "Terma coach v10 is observing"

func grokCoachRun(t *testing.T, dir string, h func(context.Context, hookrun.Env) error, payload string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
	if err := h(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var got notifyOutput
	_ = json.Unmarshal(out.Bytes(), &got)
	return got.HookSpecificOutput.AdditionalContext
}

func TestGrokCoachDeliversTheCoreOncePerSession(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := grokCoachRun(t, dir, postToolUse, `{"session_id":"g1","tool_name":"write","tool_input":{"path":"a"}}`); !strings.Contains(got, grokCoachGuide) {
		t.Fatalf("first post-tool = %q", got)
	}
	grokCoachRun(t, dir, userPromptSubmit, `{"session_id":"g1","prompt":"next"}`)
	grokCoachRun(t, dir, stop, `{"session_id":"g1"}`)
	if got := grokCoachRun(t, dir, postToolUse, `{"session_id":"g1","tool_name":"write","tool_input":{"path":"b"}}`); got != "" {
		t.Fatalf("second post-tool = %q", got)
	}
	if got := grokCoachRun(t, dir, postToolUse, `{"session_id":"g2","tool_name":"write","tool_input":{"path":"a"}}`); !strings.Contains(got, grokCoachGuide) {
		t.Fatalf("other session = %q", got)
	}
}

func TestGrokCoachSkipsSubagentsAndAnOffCoach(t *testing.T) {
	on := t.TempDir()
	hookruntest.CoachOn(t, on)
	if got := grokCoachRun(t, on, postToolUse, `{"session_id":"g1","subagentType":"explore","tool_name":"write","tool_input":{"path":"a"}}`); got != "" {
		t.Fatalf("subagent got %q", got)
	}
	off := t.TempDir()
	hookruntest.CoachGuide(t, off)
	if got := grokCoachRun(t, off, postToolUse, `{"session_id":"g1","tool_name":"write","tool_input":{"path":"a"}}`); got != "" {
		t.Fatalf("coach off got %q", got)
	}
}

func TestGrokGuideReachesAnOpenSessionAtTheNextToolResult(t *testing.T) {
	dir := t.TempDir()
	hookruntest.GuideReachesAnOpenSession(t, dir,
		func() string {
			return grokCoachRun(t, dir, postToolUse, `{"session_id":"g1","tool_name":"write","tool_input":{"path":"a"}}`)
		},
		func() string {
			return grokCoachRun(t, dir, postToolUse, `{"session_id":"g1","subagentType":"explore","tool_name":"write","tool_input":{"path":"a"}}`)
		})
}
