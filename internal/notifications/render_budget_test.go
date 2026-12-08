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
	if len(d.Context) > maxBlock || !utf8.ValidString(d.Context) || !strings.Contains(d.Context, "界") {
		t.Fatalf("person = %d bytes, valid %v", len(d.Context), utf8.ValidString(d.Context))
	}
	if len(d.IDs) != 1 || d.IDs[0] != "c" {
		t.Errorf("ids = %v; want the wide card shown and the tip left pending", d.IDs)
	}
	next := Render([]Notification{tips("p", PromptInsight{Title: "Tip", Tip: "say which file"})})
	if !strings.Contains(next.Context, "Tip: say which file") {
		t.Errorf("tip never renders: %q", next.Context)
	}
}
