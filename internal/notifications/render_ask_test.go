package notifications

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestPersonStepsLeaveAllFourAsksForAgents(t *testing.T) {
	var person Insight
	if err := json.Unmarshal([]byte(`{"title":"Plan","recommendation":"Outline first","remediation":"Name the goal.\nList the files.","remediation_for":"person","action_type":"add_rule"}`), &person); err != nil {
		t.Fatal(err)
	}
	agent := Insight{Title: "Tests", Remediation: "Add a test rule", RemediationFor: ForAgent, ActionType: "add_rule"}
	d := render(cards("run", 0, person, agent, agent, agent, agent))
	if !strings.Contains(d.Context, "[HABIT] Plan: Outline first | Name the goal. List the files.") ||
		strings.Count(d.Context, "[ASK add_rule] Tests") != 4 || strings.Count(d.Context, "Proposed change:") != 4 {
		t.Errorf("context = %s", d.Context)
	}
}

func TestRenderNeverCutsAnAsk(t *testing.T) {
	wide := strings.Repeat("界", maxLine)
	d := render(
		score("s", 70, nil, 0),
		cards("c", 0, Insight{Title: wide, Recommendation: wide, Remediation: "Add a rule"}),
	)
	if strings.Contains(d.Context, "[ASK") || !slices.Equal(d.IDs, []string{"s", "c"}) {
		t.Errorf("an ask over the line cap was cut or left pending: ids %v\n%s", d.IDs, d.Context)
	}
}

func TestRenderSkipsAnOversizedAskAndShowsTheRest(t *testing.T) {
	wide := strings.Repeat("界", maxLine)
	d := render(
		cards("c", 0, Insight{Title: wide, Recommendation: wide, Remediation: "Add a rule"}),
		tips("p", PromptInsight{Title: "Tip", Tip: "say which file"}),
	)
	if strings.Contains(d.Context, "[ASK") || !strings.Contains(d.Context, "[TIP] Tip: say which file") || !slices.Equal(d.IDs, []string{"c", "p"}) {
		t.Errorf("ids %v\n%s", d.IDs, d.Context)
	}
}

func TestRenderTagsOnlyAPlainActionType(t *testing.T) {
	d := render(cards("c", 0, Insight{Title: "T", Recommendation: "R", Remediation: "F", ActionType: "x] [HABIT"}))
	if !strings.Contains(d.Context, "- [ASK change] T: R | Proposed change: F") {
		t.Errorf("context = %s", d.Context)
	}
}
