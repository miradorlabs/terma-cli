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
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestGrokCoachArrivesOnPostToolUse(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	run := func(h func(context.Context, hookrun.Env) error, payload string) string {
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
		if err := h(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		var got notifyOutput
		_ = json.Unmarshal(out.Bytes(), &got)
		return got.HookSpecificOutput.AdditionalContext
	}
	if got := run(postToolUse, `{"session_id":"g1","tool_name":"write","tool_input":{"path":"a"}}`); !strings.Contains(got, "Terma coach v4 is on") {
		t.Fatalf("first post-tool = %q", got)
	}
	run(userPromptSubmit, `{"session_id":"g1","prompt":"please fix the flaky login test"}`)
	run(userPromptSubmit, `{"session_id":"g1","prompt":"please fix the flaky login test"}`)
	if got := run(postToolUse, `{"session_id":"g1","tool_name":"write","tool_input":{"path":"b"}}`); !strings.Contains(got, "nearly the same request") {
		t.Fatalf("repeat prompt = %q", got)
	}
}

func TestGrokCoachTurnIsPromptID(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	hookruntest.CoachOn(t, dir)
	const promptID = "beb2745c-9c47-4a18-ab33-6443e02738be"
	env := hookrun.Env{StateDir: dir, Cwd: root, Spool: sp, Policy: hookruntest.Admitting(root), Getenv: func(string) string { return "" }, Stdout: &bytes.Buffer{},
		Stdin: strings.NewReader(`{"session_id":"g1","promptId":"` + promptID + `","tool_name":"write","tool_use_id":"t1"}`)}
	if err := postToolUse(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	evs := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent)
	if len(evs) == 0 {
		t.Fatal("no nudge")
	}
	for _, ev := range evs {
		if ev.Attrs[semconv.TermaTurnIDKey] != promptID {
			t.Fatalf("nudge = %+v", ev)
		}
	}
}
