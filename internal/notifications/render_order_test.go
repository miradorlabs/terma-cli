package notifications

import (
	"strings"
	"testing"
	"time"
)

func TestRenderOrdersScoreThenHabitsThenTips(t *testing.T) {
	d := Render([]Notification{
		tips("p", PromptInsight{Title: "Tip", Tip: "say which file"}),
		cards("c", time.Minute, Insight{Title: "Card", Recommendation: "outline first", RemediationFor: "person"}),
		score("s", 72, nil, time.Hour),
	})
	score, card, tip := strings.Index(d.Context, "[SCORE]"), strings.Index(d.Context, "[HABIT] Card:"), strings.Index(d.Context, "[TIP] Tip:")
	if score < 0 || card < score || tip < card {
		t.Errorf("model lines out of order:\n%s", d.Context)
	}
}

func TestRenderSkipsANotificationWithoutItsPayload(t *testing.T) {
	d := Render([]Notification{
		{ID: "s", Type: TypeSessionScore},
		{ID: "c", Type: TypeSessionInsights},
		{ID: "p", Type: TypePromptInsights},
		score("ok", 70, nil, 0),
	})
	if len(d.IDs) != 1 || d.IDs[0] != "ok" {
		t.Errorf("ids = %v; want only the notification that carries a payload", d.IDs)
	}
}
