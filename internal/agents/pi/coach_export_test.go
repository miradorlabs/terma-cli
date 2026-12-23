package pi

import (
	"strings"
	"testing"
)

func TestReplayCoachReachesTheModelHiddenAndStaysOutOfExports(t *testing.T) {
	t.Parallel()
	const mark = "Terma coach: COACH-MARKER-PI"
	r := replay(t, recording("1.6.1", "01-print-baseline.1"), replayOptions{CoachReply: mark})
	if len(r.Injected) == 0 {
		t.Fatal("no prompt carried the coach's text to the model")
	}
	for _, m := range r.Injected {
		if m.CustomType != "terma" || m.Display || m.Content != mark {
			t.Errorf("injected %+v", m)
		}
	}
	if len(r.Rewritten) == 0 {
		t.Fatal("no tool result carried the coach's text to the model")
	}
	for id, content := range r.Rewritten {
		if !strings.Contains(string(content), "COACH-MARKER-PI") {
			t.Errorf("tool %s: the model saw %s, without the coach's text", id, content)
		}
	}
	if len(r.tools()) == 0 {
		t.Fatal("no tool spans")
	}
	for _, s := range r.tools() {
		if s.Attrs.str("gen_ai.tool.call.result") == "" {
			t.Errorf("%s: no exported result", s.Attrs.str("gen_ai.tool.call.id"))
		}
	}
	for _, p := range r.Posts {
		if strings.Contains(p.Body, "COACH-MARKER-PI") {
			t.Errorf("%s carried the coach's text: %s", p.Path, p.Body)
		}
	}
}
