package pi

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestPiCoachFailuresKeepTheirReason(t *testing.T) {
	run := func(errs []string) string {
		dir := t.TempDir()
		hookruntest.CoachOn(t, dir)
		piCoachRun(t, dir, 1, "pi-coach-prompt", map[string]any{"prompt": "fix the build"})
		var got string
		for i, c := range []string{"npm test a", "npm test b", "npm test c"} {
			got += piCoachRun(t, dir, 2+i, "pi-coach-tool", map[string]any{"tool": "bash", "input": map[string]any{"command": c}, "is_error": true, "error": errs[i]})
		}
		return got
	}
	if got := run([]string{"EEXIST: file already exists", "Could not find the exact text", "permission denied"}); strings.Contains(got, "has failed 3 times") {
		t.Fatalf("unrelated failures nudged as one: %q", got)
	}
	if got := run([]string{"permission denied", "permission denied", "permission denied"}); !strings.Contains(got, "has failed 3 times") {
		t.Fatalf("one failure three times = %q", got)
	}
}

func TestPiExtensionForwardsFailureText(t *testing.T) {
	r := replay(t, recording("1.6.1", "07-failed-edit.1"), replayOptions{})
	var errs []string
	for _, h := range r.hooks("pi-coach-tool") {
		failed, _ := h["is_error"].(bool)
		if e := gstr(h, "error"); failed != (e != "") {
			t.Errorf("%s: is_error %v with error %q", gstr(h, "tool"), failed, e)
		} else if failed {
			errs = append(errs, e)
		}
	}
	if len(errs) < 2 || !strings.HasPrefix(errs[0], "Could not find the exact text in notes.txt.") || !strings.HasPrefix(errs[1], "EEXIST: file already exists") {
		t.Fatalf("failure texts = %q", errs)
	}
}

func TestPiExtensionQualifiesCoachCallIDs(t *testing.T) {
	r := replay(t, recording("1.6.1", "07-two-calls-one-reply.1"), replayOptions{})
	hooks := r.hooks("pi-coach-tool")
	if len(hooks) < 2 {
		t.Fatalf("coach calls = %d", len(hooks))
	}
	for _, h := range hooks {
		id := gstr(h, "tool_call_id")
		if _, ok := spanByID(r.tools(), id); !ok || !strings.HasPrefix(id, gstr(h, "session_id")+":") {
			t.Errorf("coach call ID %q is not the exported one", id)
		}
	}
}
