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

func TestCopilotCoachStartsAndNudgesAfterTheFailingCall(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := copilotCoachRun(t, dir, sessionStart, `{"session_id":"p1"}`); !strings.Contains(got, "copilot-instructions.md") {
		t.Fatalf("start = %q", got)
	}
	var got string
	for _, c := range []string{"a", "b", "c"} {
		got = copilotCoachRun(t, dir, postToolUse, `{"session_id":"p1","tool_name":"bash","tool_input":{"command":"make test `+c+`"},"tool_result":{"result_type":"failure"}}`)
	}
	if !strings.Contains(got, "`bash` has failed 3 times") {
		t.Fatalf("third failure = %q", got)
	}
}

func TestCopilotCoachIgnoresCallsThatNeverRan(t *testing.T) {
	for result, ran := range map[string]bool{"denied": false, "rejected": false, "failure": true} {
		dir := t.TempDir()
		hookruntest.CoachOn(t, dir)
		copilotCoachRun(t, dir, sessionStart, `{"session_id":"p1"}`)
		copilotCoachRun(t, dir, postToolUse, `{"session_id":"p1","tool_name":"Edit","tool_use_id":"e1","tool_input":{"path":"/r/a.go","old_str":"a","new_str":"b"},"tool_result":{"result_type":"success"}}`)
		var got string
		for _, id := range []string{"a", "b", "c"} {
			got += copilotCoachRun(t, dir, postToolUse, `{"session_id":"p1","tool_name":"bash","tool_use_id":"`+id+`","tool_input":{"command":"go test ./..."},"tool_result":{"result_type":"`+result+`"}}`)
		}
		copilotCoachRun(t, dir, stop, `{"session_id":"p1"}`)
		got += copilotCoachRun(t, dir, postToolUse, `{"session_id":"p1","tool_name":"bash","tool_use_id":"d","tool_input":{"command":"ls"},"tool_result":{"result_type":"success"}}`)
		if untested, failing := strings.Contains(got, "without running a test"), strings.Contains(got, "has failed 3 times"); untested == ran || failing != ran {
			t.Errorf("%s: untested-change nudge %v, failure nudge %v", result, untested, failing)
		}
	}
}
