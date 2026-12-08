package notifications

import (
	"strings"
	"testing"
)

func TestRenderNeverCutsAnAsk(t *testing.T) {
	wide := strings.Repeat("界", maxLine)
	d := Render([]Notification{
		score("s", 70, nil, 0),
		cards("c", 0, Insight{Title: wide, Recommendation: wide, Remediation: "Add a rule"}),
	})
	if strings.Contains(d.Context, "[ASK") || len(d.IDs) != 1 || d.IDs[0] != "s" {
		t.Errorf("an ask that does not fit was shown or used up: ids %v\n%s", d.IDs, d.Context)
	}
}

func TestRenderSkipsAnOversizedAskAndShowsTheRest(t *testing.T) {
	wide := strings.Repeat("界", maxLine)
	d := Render([]Notification{
		cards("c", 0, Insight{Title: wide, Recommendation: wide, Remediation: "Add a rule"}),
		tips("p", PromptInsight{Title: "Tip", Tip: "say which file"}),
	})
	if strings.Contains(d.Context, "[ASK") || !strings.Contains(d.Context, "[TIP] Tip: say which file") || len(d.IDs) != 1 || d.IDs[0] != "p" {
		t.Errorf("ids %v\n%s", d.IDs, d.Context)
	}
}

func TestRenderTagsOnlyAPlainActionType(t *testing.T) {
	d := Render([]Notification{cards("c", 0, Insight{Title: "T", Recommendation: "R", Remediation: "F", ActionType: "x] [HABIT"})})
	if !strings.Contains(d.Context, "- [ASK change] T: R | Fix prompt: F") {
		t.Errorf("context = %s", d.Context)
	}
}
