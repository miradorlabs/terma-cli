package notifications

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRenderCapsAWideCardAndDefersOnlyWhatDidNotFit(t *testing.T) {
	wide := strings.Repeat("界", maxLine)
	ns := []Notification{
		cards("c", 0, Insight{Title: wide, RemediationFor: "person"}, Insight{Title: "B" + wide, RemediationFor: "person"}),
		tips("p", PromptInsight{Title: "Tip", Tip: "say which file"}),
	}
	d := Render(ns, nil, at)
	if len(d.Context) > maxBlock || !utf8.ValidString(d.Context) || !strings.Contains(d.Context, "界…") || strings.Contains(d.Context, "B界") {
		t.Fatalf("context = %d bytes, valid %v", len(d.Context), utf8.ValidString(d.Context))
	}
	if !slices.Equal(d.IDs, []string{"c#0", "p"}) {
		t.Errorf("ids = %v; want the first card and the tip shown, the second card pending", d.IDs)
	}
	next := Render(ns, d.IDs, at)
	if strings.Count(next.Context, "\n- ") != 1 || !strings.Contains(next.Context, "B界") || !slices.Equal(next.IDs, []string{"c"}) {
		t.Errorf("next = %v\n%s", next.IDs, next.Context)
	}
}
