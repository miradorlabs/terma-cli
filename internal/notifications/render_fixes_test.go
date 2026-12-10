package notifications

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func render(ns ...Notification) Delivery { return Render(ns, nil, at) }

func TestRenderCapsTipsAcrossNotifications(t *testing.T) {
	d := render(tips("p1", PromptInsight{Title: "A", Tip: "a"}, PromptInsight{Title: "B", Tip: "b"}),
		tips("p2", PromptInsight{Title: "C", Tip: "c"}, PromptInsight{Title: "D", Tip: "d"}))
	if n := strings.Count(d.Context, "[TIP]"); n != maxPromptCards {
		t.Errorf("%d tips, want %d:\n%s", n, maxPromptCards, d.Context)
	}
}

func TestRenderCapsTheWholeLine(t *testing.T) {
	long := strings.Repeat("w", maxLine-10)
	d := render(cards("c", 0, Insight{Title: long, Recommendation: long}))
	for _, l := range strings.Split(d.Context, "\n")[1:] {
		if n := utf8.RuneCountInString(strings.TrimPrefix(l, "- ")); n > maxLine {
			t.Errorf("line is %d runes (cap %d)", n, maxLine)
		}
	}
}

func TestRenderKeepsOnlyTheLatestScore(t *testing.T) {
	d := render(score("old", 50, nil, time.Hour), score("new", 60, nil, time.Minute))
	if strings.Count(d.Context, "[SCORE]") != 1 || !strings.Contains(d.Context, "Session score 60") || len(d.IDs) != 2 {
		t.Errorf("ids %v\n%s", d.IDs, d.Context)
	}
}

func TestRenderSaysAnUnchangedScoreIsUnchanged(t *testing.T) {
	prev := 74.0
	d := render(score("s", 74, &prev, 0))
	if !strings.Contains(d.Context, "Session score 74 (unchanged)") {
		t.Errorf("context = %s", d.Context)
	}
}

func TestTakeBringsBackCardsThatDidNotFit(t *testing.T) {
	dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	var many []Insight
	for i := range 12 {
		many = append(many, Insight{Title: fmt.Sprintf("Card%02d", i), Recommendation: strings.Repeat("r", 900)})
	}
	if err := Deliver(dir, s, acct, []Notification{cards("big", 0, many...)}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for range 4 {
		d, ok := Take(dir, s, acct, at)
		if !ok {
			break
		}
		for _, c := range many {
			if strings.Contains(d.Context, c.Title+":") {
				seen[c.Title]++
			}
		}
	}
	for _, c := range many {
		if seen[c.Title] != 1 {
			t.Errorf("%s shown %d times, want once", c.Title, seen[c.Title])
		}
	}
}

func TestRenderKeepsTheCapsAcrossPrompts(t *testing.T) {
	big := strings.Repeat("r", 1100)
	var cs []Insight
	for i := range 6 {
		cs = append(cs, Insight{Title: fmt.Sprintf("Ask%d", i), Recommendation: big, Remediation: "x"})
	}
	var ps []PromptInsight
	for i := range 3 {
		ps = append(ps, PromptInsight{Title: fmt.Sprintf("Tip%d", i), Tip: big})
	}
	ns := []Notification{cards("c", 0, cs...), tips("p", ps...)}
	var shown []string
	asks, tipsSeen := 0, 0
	for range 5 {
		d := Render(ns, shown, at)
		if d.Empty() {
			break
		}
		asks += strings.Count(d.Context, "[ASK")
		tipsSeen += strings.Count(d.Context, "[TIP]")
		shown = append(shown, d.IDs...)
	}
	if asks != maxAsks || tipsSeen != maxPromptCards {
		t.Errorf("showed %d asks and %d tips over the prompts, want %d and %d", asks, tipsSeen, maxAsks, maxPromptCards)
	}
}

func TestTakeKeepsARunWhoseIDHasTheSeparator(t *testing.T) {
	dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	if err := Deliver(dir, s, acct, []Notification{score("run#1", 70, nil, 0)}); err != nil {
		t.Fatal(err)
	}
	if _, ok := Take(dir, s, acct, at); !ok {
		t.Fatal("did not show the score")
	}
	if d, ok := Take(dir, s, acct, at); ok {
		t.Errorf("showed the run again: %+v", d)
	}
}
