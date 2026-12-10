package notifications

import (
	"strings"
	"testing"
)

func TestIntroAlwaysShowsTheMuteLine(t *testing.T) {
	if !strings.Contains(Intro(InstructionFiles, AskInText), "always closing it, before any questions, with the closing line given after the items, verbatim.") {
		t.Error("the intro does not ask for the mute line")
	}
}

func TestIntroStaysShort(t *testing.T) {
	for ask, limit := range map[string]int{AskInText: 250, AskWithTool("ask_user"): 265} {
		if n := len(strings.Fields(Intro(InstructionFiles, ask))); n > limit {
			t.Errorf("intro is %d words (cap %d) with ask %q", n, limit, ask)
		}
	}
}
