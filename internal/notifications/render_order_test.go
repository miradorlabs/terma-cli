package notifications

import (
	"strings"
	"testing"
	"time"
)

func TestRenderOrdersScoreThenCardsThenTips(t *testing.T) {
	d := Render([]Notification{
		tips("p", PromptInsight{Title: "Tip", Tip: "say which file"}),
		cards("c", time.Minute, Insight{Title: "Card", Recommendation: "outline first", RemediationFor: "person"}),
		score("s", 72, nil, time.Hour),
	}, Both)
	score, card, tip := strings.Index(d.Person, "Session score"), strings.Index(d.Person, "Card:"), strings.Index(d.Person, "Tip:")
	if score < 0 || card < score || tip < card {
		t.Errorf("person lines out of order:\n%s", d.Person)
	}
}

func TestRenderSkipsANotificationWithoutItsPayload(t *testing.T) {
	d := Render([]Notification{
		{ID: "s", Type: TypeSessionScore},
		{ID: "c", Type: TypeSessionInsights},
		{ID: "p", Type: TypePromptInsights},
		score("ok", 70, nil, 0),
	}, Both)
	if len(d.IDs) != 1 || d.IDs[0] != "ok" {
		t.Errorf("ids = %v; want only the notification that carries a payload", d.IDs)
	}
}
