package notifications

import (
	"strings"
	"testing"
)

func TestIntroStaysShort(t *testing.T) {
	for ask, limit := range map[string]int{AskInText: 230, AskWithTool("ask_user"): 250} {
		if n := len(strings.Fields(Intro(InstructionFiles, ask))); n > limit {
			t.Errorf("intro is %d words (cap %d) with ask %q", n, limit, ask)
		}
	}
}
