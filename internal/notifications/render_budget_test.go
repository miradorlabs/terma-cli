package notifications

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRenderFitsAWideUnicodeCardAndKeepsGoing(t *testing.T) {
	wide := strings.Repeat("界", maxLine)
	d := Render([]Notification{
		cards("c", 0, Insight{Title: wide, Recommendation: wide, RemediationFor: "person"}),
		tips("p", PromptInsight{Title: "Tip", Tip: "say which file"}),
	})
	if len(d.Model) > maxBlock || !utf8.ValidString(d.Model) || !strings.Contains(d.Model, "界") {
		t.Fatalf("person = %d bytes, valid %v", len(d.Model), utf8.ValidString(d.Model))
	}
	if len(d.IDs) != 1 || d.IDs[0] != "c" {
		t.Errorf("ids = %v; want the wide card shown and the tip left pending", d.IDs)
	}
	next := Render([]Notification{tips("p", PromptInsight{Title: "Tip", Tip: "say which file"})})
	if !strings.Contains(next.Model, "Tip: say which file") {
		t.Errorf("tip never renders: %q", next.Model)
	}
}
