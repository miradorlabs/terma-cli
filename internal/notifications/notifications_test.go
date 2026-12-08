package notifications

import (
	"os"
	"strings"
	"testing"
	"time"
)

var (
	at    = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	acct  = Owner{Account: "acct", Project: "project-a"}
	other = Owner{Account: "other", Project: "project-a"}
	moved = Owner{Account: "acct", Project: "project-b"}
)

func score(id string, n int32, prev *float64, ago time.Duration) Notification {
	return Notification{ID: id, Type: TypeSessionScore, CreatedAt: at.Add(-ago), SessionScore: &Score{Score: n, DoNext: "Write\nthe plan first", PreviousScore: prev}}
}

func cards(id string, ago time.Duration, cs ...Insight) Notification {
	return Notification{ID: id, Type: TypeSessionInsights, CreatedAt: at.Add(-ago), SessionInsights: &Insights{Cards: cs}}
}

func tips(id string, cs ...PromptInsight) Notification {
	return Notification{ID: id, Type: TypePromptInsights, CreatedAt: at, PromptInsights: &PromptInsights{Cards: cs}}
}

func TestMergeKeepsTheNewestRunOfEachTypeOnce(t *testing.T) {
	got := Merge([]Notification{score("old", 50, nil, time.Hour), cards("c1", time.Hour)},
		[]Notification{score("new", 70, nil, time.Minute), score("new", 70, nil, time.Minute), {ID: "bad", Type: TypeSessionScore}, {ID: "", Type: TypePromptInsights}})
	if len(got) != 2 || got[0].ID != "c1" || got[1].ID != "new" {
		t.Fatalf("merged = %+v", got)
	}
}

func TestRenderSplitsByAudienceAndCaps(t *testing.T) {
	prev := 61.6
	d := Render([]Notification{
		score("s", 72, &prev, 0),
		cards("c", 0,
			Insight{Title: "Run tests", Recommendation: "run go test first", RemediationFor: ForAgent},
			Insight{Title: "Plan", Recommendation: "outline before editing", RemediationFor: "person"},
			Insight{Title: "A2", Recommendation: "x", RemediationFor: ForAgent},
			Insight{Title: "A3", Recommendation: "y", RemediationFor: ForAgent},
			Insight{Title: "A4", Recommendation: "z", RemediationFor: ForAgent}),
		tips("p", PromptInsight{Title: "Name files", Tip: "say which file"}, PromptInsight{Title: "T2", Tip: "b"}, PromptInsight{Title: "T3", Tip: "c"}),
	}, Both)
	if !strings.Contains(d.Model, "- Run tests: run go test first") || strings.Contains(d.Model, "A4") || strings.Contains(d.Model, "Plan") {
		t.Errorf("model = %q", d.Model)
	}
	for _, want := range []string{"Session score 72 (was 62): Write the plan first", "- Plan: outline before editing", "- Name files: say which file", "- T2: b"} {
		if !strings.Contains(d.Person, want) {
			t.Errorf("person lacks %q:\n%s", want, d.Person)
		}
	}
	if strings.Contains(d.Person, "T3") || strings.Contains(d.Person, "Run tests") {
		t.Errorf("person = %q", d.Person)
	}
	long := strings.Repeat("word ", 400)
	var many []Insight
	for range 20 {
		many = append(many, Insight{Title: long, Recommendation: long})
	}
	big := Render([]Notification{cards("big", 0, many...), score("s", 1, nil, 0)}, Both)
	if n := len(big.Model) + len(big.Person); n > maxBlock || big.Person == "" {
		t.Errorf("rendered %d bytes (cap %d), person %q", n, maxBlock, big.Person)
	}
}

func TestTakeShowsEachNotificationOnceAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	s := Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, Both, at); ok {
		t.Fatal("showed something before any inbox")
	}
	if subs := Subscriptions(dir, at.Add(time.Minute), time.Hour); len(subs) != 1 || subs[0].Account != acct.Account || subs[0].Session != s {
		t.Fatalf("subscriptions = %+v", subs)
	}
	if subs := Subscriptions(dir, at.Add(3*time.Hour), 2*time.Hour); len(subs) != 0 {
		t.Fatalf("an old subscription is still listed: %+v", subs)
	}
	if err := Deliver(dir, s, acct, []Notification{score("r1", 80, nil, 0)}); err != nil {
		t.Fatal(err)
	}
	for _, o := range []Owner{other, moved} {
		if _, ok := Take(dir, s, o, Both, at); ok {
			t.Errorf("showed an inbox to %+v", o)
		}
	}
	d, ok := Take(dir, s, acct, Both, at)
	if !ok || !strings.Contains(d.Person, "Session score 80") || len(d.IDs) != 1 {
		t.Fatalf("take = %+v, %v", d, ok)
	}
	if _, ok := Take(dir, s, acct, Both, at); ok {
		t.Error("showed the same notification twice")
	}
	if err := Deliver(dir, s, acct, []Notification{score("r2", 90, nil, -time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, Both, at); !ok || !strings.Contains(d.Person, "Session score 90") {
		t.Errorf("a newer run was not shown: %+v", d)
	}

	if err := Deliver(dir, s, acct, []Notification{cards("r3", -2*time.Minute, Insight{Title: "T", Recommendation: "R", RemediationFor: ForAgent})}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(dir, kindShown), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Take(dir, s, acct, Both, at); ok {
		t.Error("showed with an unreadable shown file")
	}
	if _, ok := Take(dir, s, acct, Both, at); ok {
		t.Error("a rewritten shown file did not keep what was pending at the time as seen")
	}
}

func TestCursorIsKeptPerAccount(t *testing.T) {
	dir := t.TempDir()
	s := Session{Harness: "agent", ID: "sess-1"}
	if ReadCursor(dir, s, acct) != nil {
		t.Fatal("a cursor with no file")
	}
	if err := WriteCursor(dir, s, acct, Cursor{SessionScore: &at}); err != nil {
		t.Fatal(err)
	}
	if c := ReadCursor(dir, s, acct); c == nil || !c.SessionScore.Equal(at) {
		t.Errorf("cursor = %+v", c)
	}
	if ReadCursor(dir, s, other) != nil || ReadCursor(dir, s, moved) != nil {
		t.Error("another account or project read the cursor")
	}
	if err := os.WriteFile(s.path(dir, kindSince), []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ReadCursor(dir, s, acct) != nil {
		t.Error("an unreadable cursor was read")
	}
}

func TestInvalidSessionsWriteNothing(t *testing.T) {
	dir := t.TempDir()
	for _, s := range []Session{{Harness: "a~b", ID: "x"}, {Harness: "a", ID: "../x"}, {Harness: "", ID: "x"}} {
		if _, ok := Take(dir, s, acct, Both, at); ok {
			t.Errorf("%+v was taken", s)
		}
	}
	if _, err := os.Stat(Dir(dir)); !os.IsNotExist(err) {
		t.Errorf("wrote a notifications dir: %v", err)
	}
}

func TestTakeKeepsWhatAnAgentCannotShow(t *testing.T) {
	dir := t.TempDir()
	s := Session{Harness: "agent", ID: "sess-1"}
	modelOnly := Channels{Model: true}
	Take(dir, s, acct, modelOnly, at)
	if err := Deliver(dir, s, acct, []Notification{score("r1", 80, nil, 0)}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, modelOnly, at); ok {
		t.Fatalf("a model-only agent took a score: %+v", d)
	}
	if err := Deliver(dir, s, acct, []Notification{cards("r2", -time.Minute, Insight{Title: "T", Recommendation: "R", RemediationFor: ForAgent})}); err != nil {
		t.Fatal(err)
	}
	d, ok := Take(dir, s, acct, modelOnly, at)
	if !ok || d.Person != "" || !strings.Contains(d.Model, "T: R") || len(d.IDs) != 1 || d.IDs[0] != "r2" {
		t.Fatalf("take = %+v, %v", d, ok)
	}
	if d, ok := Take(dir, s, acct, Both, at); !ok || !strings.Contains(d.Person, "Session score 80") || d.Model != "" {
		t.Errorf("the score was not kept for an agent that shows it: %+v", d)
	}
}
