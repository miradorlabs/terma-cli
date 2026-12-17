package copilot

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

func copilotCoachRun(t *testing.T, dir string, h func(context.Context, hookrun.Env) error, payload string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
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
	return got.AdditionalContext
}

func TestCopilotCoachStartsAndNudgesAtTheNextPrompt(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := copilotCoachRun(t, dir, sessionStart, `{"session_id":"p1"}`); !strings.Contains(got, "copilot-instructions.md") {
		t.Fatalf("start = %q", got)
	}
	for _, c := range []string{"a", "b", "c"} {
		copilotCoachRun(t, dir, postToolUse, `{"session_id":"p1","tool_name":"bash","tool_input":{"command":"make test `+c+`"},"tool_result":{"result_type":"failure"}}`)
	}
	if got := copilotCoachRun(t, dir, prompt, `{"session_id":"p1","prompt":"again"}`); !strings.Contains(got, "`bash` has failed 3 times") {
		t.Fatalf("prompt = %q", got)
	}
}
