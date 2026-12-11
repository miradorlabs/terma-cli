package notifications

import (
	"strings"
	"testing"
)

func TestIntroAlwaysShowsTheMuteLine(t *testing.T) {
	if !strings.Contains(Intro(InstructionFiles, AskInText), "ending with the closing line below, verbatim.") {
		t.Error("the intro does not ask for the mute line")
	}
}

func TestIntroKeepsTheSectionToThisReply(t *testing.T) {
	intro := Intro(InstructionFiles, AskInText)
	for _, want := range []string{"end only this reply", `Later replies without new <terma_data>: no Terma section, "nothing new" note or closing line.`} {
		if !strings.Contains(intro, want) {
			t.Errorf("intro lacks %q", want)
		}
	}
	if strings.Contains(intro, "always closing it") {
		t.Error("intro still says always")
	}
}

func TestIntroStaysShort(t *testing.T) {
	for ask, limit := range map[string]int{AskInText: 250, AskWithTool("ask_user"): 265} {
		if n := len(strings.Fields(Intro(InstructionFiles, ask))); n > limit {
			t.Errorf("intro is %d words (cap %d) with ask %q", n, limit, ask)
		}
	}
}
