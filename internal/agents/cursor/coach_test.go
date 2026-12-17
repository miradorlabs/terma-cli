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
)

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

func TestCursorCoachStartsAndRepeatsCoreOnceForTheDroppedStartBug(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := cursorCoachRun(t, dir, sessionStart, `{"conversation_id":"c1"}`); !strings.Contains(got, "Terma coach v3 is on") {
		t.Fatalf("start = %q", got)
	}
	if got := cursorCoachRun(t, dir, postToolUse, `{"conversation_id":"c1","tool_name":"Read","tool_input":{"path":"a"}}`); !strings.Contains(got, "Terma coach v3 is on") {
		t.Fatalf("first tool = %q", got)
	}
	if got := cursorCoachRun(t, dir, postToolUse, `{"conversation_id":"c1","tool_name":"Read","tool_input":{"path":"b"}}`); got != "" {
		t.Fatalf("second tool = %q", got)
	}
}

func TestCursorCoachNudgesOnRepeatedFailuresAndReinjectsAfterCompaction(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	cursorCoachRun(t, dir, sessionStart, `{"conversation_id":"c1"}`)
	cursorCoachRun(t, dir, postToolUse, `{"conversation_id":"c1","tool_name":"Read","tool_input":{"path":"a"}}`)
	var got string
	for _, c := range []string{"npm test a", "npm test b", "npm test c"} {
		got = cursorCoachRun(t, dir, postToolUseFailure, `{"conversation_id":"c1","tool_name":"Shell","failure_type":"error","tool_input":{"command":"`+c+`"}}`)
	}
	if !strings.Contains(got, "Terma coach: `Shell` has failed 3 times") {
		t.Fatalf("failure nudge = %q", got)
	}
	cursorCoachRun(t, dir, preCompact, `{"conversation_id":"c1"}`)
	if got := cursorCoachRun(t, dir, postToolUse, `{"conversation_id":"c1","tool_name":"Read","tool_input":{"path":"z"}}`); !strings.Contains(got, "Terma coach v3 is on") {
		t.Fatalf("after compaction = %q", got)
	}
}
