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
	if len(r.tools()) == 0 {
		t.Fatal("no tool spans")
	}
	for _, p := range r.Posts {
		if strings.Contains(p.Body, "COACH-MARKER-PI") {
			t.Errorf("%s carried the coach's text: %s", p.Path, p.Body)
		}
	}
}
