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
	if got := agyCoachRun(t, dir, preInvocation, `{"conversationId":"c1","invocationNum":0,"lastUserInput":"hi"}`); !strings.Contains(got, "Terma coach v3 is on") {
		t.Fatalf("invocation 0 = %q", got)
	}
	for _, c := range []string{"a", "b", "c"} {
		agyCoachRun(t, dir, postToolUse, `{"conversationId":"c1","toolCall":{"name":"run_command","args":{"CommandLine":"go test `+c+`"}},"error":"exit status 1"}`)
	}
	if got := agyCoachRun(t, dir, preInvocation, `{"conversationId":"c1","invocationNum":3}`); !strings.Contains(got, "`run_command` has failed 3 times") {
		t.Fatalf("mid-turn = %q", got)
	}
}
