package antigravity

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

func agyCoachRun(t *testing.T, dir string, h func(context.Context, hookrun.Env) error, payload string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
	if err := h(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var got antigravityInjection
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.InjectSteps) == 0 {
		return ""
	}
	return got.InjectSteps[0].SystemMessage.SystemMessage
}

func TestAntigravityCoachInjectsAtInvocationZeroAndNudgesMidTurn(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := agyCoachRun(t, dir, preInvocation, `{"conversationId":"c1","invocationNum":0,"lastUserInput":"hi"}`); !strings.Contains(got, "Terma coach v7 is on") {
		t.Fatalf("invocation 0 = %q", got)
	}
	for _, c := range []string{"a", "b", "c"} {
		agyCoachRun(t, dir, postToolUse, `{"conversationId":"c1","toolCall":{"name":"run_command","args":{"CommandLine":"go test `+c+`"}},"error":"exit status 1"}`)
	}
	if got := agyCoachRun(t, dir, preInvocation, `{"conversationId":"c1","invocationNum":3}`); !strings.Contains(got, "`run_command` has failed 3 times") {
		t.Fatalf("mid-turn = %q", got)
	}
}

func TestAntigravityCoachReusesInvocationTurn(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	hookruntest.CoachOn(t, dir)
	env := hookrun.Env{StateDir: dir, Cwd: root, Spool: sp, Policy: hookruntest.Admitting(root), Getenv: func(string) string { return "" }, Stdout: &bytes.Buffer{}}
	env.Stdin = strings.NewReader(`{"conversationId":"c1","invocationNum":0,"initialNumSteps":8,"lastUserInput":"hi"}`)
	if err := preInvocation(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"0", "1", "2", "3", "4", "5", "6", "7"} {
		env.Stdin = strings.NewReader(`{"conversationId":"c1","toolCall":{"name":"run_command","args":{"CommandLine":"ls ` + arg + `"}}}`)
		if err := postToolUse(t.Context(), env); err != nil {
			t.Fatal(err)
		}
	}
	env.Stdin = strings.NewReader(`{"conversationId":"c1","invocationNum":1,"initialNumSteps":10}`)
	if err := preInvocation(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	evs := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent)
	if len(evs) != 2 {
		t.Fatalf("nudges = %+v", evs)
	}
	for _, ev := range evs {
		if ev.Attrs[semconv.TermaTurnIDKey] != "turn-8" {
			t.Fatalf("nudge = %+v", ev)
		}
	}
}
