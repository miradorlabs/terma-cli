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

const agyCoachGuide = "Terma coach v10 is observing"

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

func TestAntigravityCoachDeliversTheCoreOncePerSession(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := agyCoachRun(t, dir, preInvocation, `{"conversationId":"c1","invocationNum":0,"lastUserInput":"hi"}`); !strings.Contains(got, agyCoachGuide) {
		t.Fatalf("first invocation = %q", got)
	}
	agyCoachRun(t, dir, postToolUse, `{"conversationId":"c1","toolCall":{"name":"run_command","args":{"CommandLine":"go test"}},"error":"exit status 1"}`)
	agyCoachRun(t, dir, stop, `{"conversationId":"c1","terminationReason":"NO_TOOL_CALL"}`)
	for _, payload := range []string{`{"conversationId":"c1","invocationNum":1}`, `{"conversationId":"c1","invocationNum":0,"lastUserInput":"next"}`} {
		if got := agyCoachRun(t, dir, preInvocation, payload); got != "" {
			t.Fatalf("%s injected %q", payload, got)
		}
	}
	if got := agyCoachRun(t, dir, preInvocation, `{"conversationId":"c2","invocationNum":0,"lastUserInput":"hi"}`); !strings.Contains(got, agyCoachGuide) {
		t.Fatalf("other conversation = %q", got)
	}
}

func TestAntigravityCoachOffInjectsNothing(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachGuide(t, dir)
	if got := agyCoachRun(t, dir, preInvocation, `{"conversationId":"c1","invocationNum":0,"lastUserInput":"hi"}`); got != "" {
		t.Fatalf("coach off injected %q", got)
	}
}

func TestAntigravityGuideReachesAnOpenSessionAtTheNextInvocation(t *testing.T) {
	for name, payload := range map[string]string{
		"new prompt":        `{"conversationId":"c1","invocationNum":0,"lastUserInput":"hi"}`,
		"after tool result": `{"conversationId":"c1","invocationNum":3}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			hookruntest.GuideReachesAnOpenSession(t, dir, func() string { return agyCoachRun(t, dir, preInvocation, payload) })
		})
	}
}
