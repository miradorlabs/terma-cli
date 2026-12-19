package notifications

import (
	"fmt"
	"os"
	"runtime"
	"slices"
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

func optedIn(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := OptIn(dir, time.Time{}); err != nil {
		t.Fatal(err)
	}
	return dir
}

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
		[]Notification{score("new", 70, nil, time.Minute), score("new", 70, nil, time.Minute), {ID: "bad", Type: TypeSessionScore}, {ID: "", Type: TypePromptInsights}}, nil)
	if len(got) != 2 || got[0].ID != "c1" || got[1].ID != "new" {
		t.Fatalf("merged = %+v", got)
	}
}

func TestRenderTagsEachItemByWhatTheAgentMayDoWithIt(t *testing.T) {
	prev := 61.6
	d := render(
		score("s", 72, &prev, 0),
		cards("c", 0,
			Insight{Title: "Run tests", Recommendation: "run tests often", Remediation: "Add a rule: run go test first", RemediationFor: ForAgent, ActionType: "add_rule"},
			Insight{Title: "Plan", Recommendation: "outline before editing", RemediationFor: "person"},
			Insight{Title: "Lint", Recommendation: "use a linter", Remediation: "Install the golint skill", ActionType: "fix_tooling",
				Skill: &Skill{Name: "golint", SourceURL: "https://example.com/golint"}},
			Insight{Title: "A2", Recommendation: "x", Remediation: "do x", ActionType: ActionUnspecified},
			Insight{Title: "A3", Recommendation: "y", Remediation: "do y"},
			Insight{Title: "A4", Recommendation: "z", Remediation: "do z"},
			Insight{Remediation: "untitled"}),
		tips("p", PromptInsight{Title: "Name files", Tip: "say which file", SuggestedPrompt: "Fix the bug in\nmain.go"},
			PromptInsight{Title: "T2", Tip: "b"}, PromptInsight{Title: "T3", Tip: "c"}),
	)
	want := "Terma items:" +
		"\n- [SCORE] Session score 72 (was 62): Write the plan first" +
		"\n- [ASK add_rule] Run tests: run tests often | Proposed change: Add a rule: run go test first" +
		"\n- [ASK add_skill] Lint: use a linter | Proposed change: Install the golint skill | Skill: golint (https://example.com/golint)" +
		"\n- [ASK change] A2: x | Proposed change: do x" +
		"\n- [ASK change] A3: y | Proposed change: do y" +
		"\n- [HABIT] Plan: outline before editing" +
		"\n- [TIP] Name files: say which file | Example rephrasing (for the person only): Fix the bug in main.go" +
		"\n- [TIP] T2: b"
	if d.Context != want {
		t.Errorf("context =\n%s\nwant\n%s", d.Context, want)
	}
	if len(d.IDs) != 3 {
		t.Errorf("ids = %v", d.IDs)
	}
	if empty := render(cards("e", 0, Insight{Remediation: "x"})); !empty.Empty() || !slices.Equal(empty.IDs, []string{"e"}) {
		t.Errorf("an untitled card rendered, or its run was left open: %+v", empty)
	}
	long := strings.Repeat("word ", 400)
	var many []Insight
	for range 20 {
		many = append(many, Insight{Title: long, Recommendation: long})
	}
	big := render(score("s", 1, nil, time.Hour), cards("big", 0, many...))
	if n := len(big.Context); n > maxBlock || !strings.Contains(big.Context, "Session score 1") {
		t.Errorf("rendered %d bytes (cap %d)", n, maxBlock)
	}
}

func TestWrapPutsTheIntroBeforeTheFramedItems(t *testing.T) {
	got := Wrap(Intro(InstructionFiles, AskInText), Delivery{Context: "Terma items:\n- [TIP] T: b"})
	if got != Intro(InstructionFiles, AskInText)+"\n\n<terma_data>\nTerma items:\n- [TIP] T: b\n</terma_data>\n\nClosing line: "+MuteHint || strings.Contains(got, "AskUserQuestion") || !strings.Contains(got, "### **:: Terma**") {
		t.Errorf("wrapped =\n%s", got)
	}
}

func TestTakeShowsEachNotificationOnceAndFailsClosed(t *testing.T) {
	dir := optedIn(t)
	s := Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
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
		if _, ok := Take(dir, s, o, at); ok {
			t.Errorf("showed an inbox to %+v", o)
		}
	}
	d, ok := Take(dir, s, acct, at)
	if !ok || !strings.Contains(d.Context, "Session score 80") || len(d.IDs) != 1 {
		t.Fatalf("take = %+v, %v", d, ok)
	}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Error("showed the same notification twice")
	}
	if err := Deliver(dir, s, acct, []Notification{score("r2", 90, nil, -time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, at); !ok || !strings.Contains(d.Context, "Session score 90") {
		t.Errorf("a newer run was not shown: %+v", d)
	}

	if err := Deliver(dir, s, acct, []Notification{cards("r3", -2*time.Minute, Insight{Title: "T", Recommendation: "R", RemediationFor: ForAgent})}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(dir, acct, kindShown), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Error("showed with an unreadable shown file")
	}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Error("a rewritten shown file did not keep what was pending at the time as seen")
	}
}

func TestCursorIsKeptPerAccount(t *testing.T) {
	dir := optedIn(t)
	s := Session{Harness: "agent", ID: "sess-1"}
	if ReadCursor(dir, s, acct) != nil {
		t.Fatal("a cursor with no file")
	}
	const sent = `{"session_score":"2026-12-08T12:00:00Z","session_score_run_id":"run-7","prompt_insights_run_id":"","next_thing":{"x":1}}`
	if err := WriteCursor(dir, s, acct, Cursor(sent)); err != nil {
		t.Fatal(err)
	}
	if c := ReadCursor(dir, s, acct); string(c) != sent {
		t.Errorf("cursor = %s, want %s", c, sent)
	}
	for _, empty := range []string{"", "null", "[]"} {
		if err := WriteCursor(dir, s, acct, Cursor(empty)); err != nil {
			t.Fatal(err)
		}
		if c := ReadCursor(dir, s, acct); string(c) != sent {
			t.Errorf("a %q next_since replaced the cursor: %s", empty, c)
		}
	}
	old := `{"account":"` + acct.Account + `","project":"` + acct.Project + `","since":{"session_score":"2026-12-08T10:00:00Z","prompt_insights":"2026-12-08T09:00:00Z"}}`
	if err := os.WriteFile(s.path(dir, acct, kindSince), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := ReadCursor(dir, s, acct); string(c) != `{"session_score":"2026-12-08T10:00:00Z","prompt_insights":"2026-12-08T09:00:00Z"}` {
		t.Errorf("a cursor file from before run ids = %s", c)
	}
	if ReadCursor(dir, s, other) != nil || ReadCursor(dir, s, moved) != nil {
		t.Error("another account or project read the cursor")
	}
	if err := os.WriteFile(s.path(dir, acct, kindSince), []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ReadCursor(dir, s, acct) != nil {
		t.Error("an unreadable cursor was read")
	}
}

func TestInvalidSessionsWriteNothing(t *testing.T) {
	dir := optedIn(t)
	for _, s := range []Session{{Harness: "a~b", ID: "x"}, {Harness: "a", ID: "../x"}, {Harness: "", ID: "x"}} {
		if _, ok := Take(dir, s, acct, at); ok {
			t.Errorf("%+v was taken", s)
		}
	}
	if entries, _ := os.ReadDir(Dir(dir)); len(entries) != 1 || entries[0].Name() != enabledFile {
		t.Errorf("wrote notification state for an invalid session: %v", entries)
	}
}

func TestAnInsightsRunKeepsItsUnshownCardsWhenATrimmedRunFollows(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	Take(dir, s, acct, at)
	deliver := func(n Notification) {
		t.Helper()
		if err := Deliver(dir, s, acct, []Notification{n}); err != nil {
			t.Fatal(err)
		}
	}
	deliver(cards("run-a", time.Hour, Insight{Title: "First card", Recommendation: "r"}))
	deliver(cards("run-b", 30*time.Minute, Insight{Title: "Second card", Recommendation: "r"}))
	d, ok := Take(dir, s, acct, at)
	if !ok || !strings.Contains(d.Context, "First card") || !strings.Contains(d.Context, "Second card") {
		t.Fatalf("a trimmed later run hid the earlier run's unshown card: %+v, %v", d, ok)
	}
	deliver(cards("run-c", 10*time.Minute, Insight{Title: "Third card", Recommendation: "r"}))
	in, _ := ReadInbox(dir, s, acct)
	if got := ids(in.Notifications); !slices.Equal(got, []string{"run-c"}) {
		t.Errorf("inbox = %v; want the shown runs gone", got)
	}
	if d, ok := Take(dir, s, acct, at); !ok || strings.Contains(d.Context, "First card") || !strings.Contains(d.Context, "Third card") {
		t.Errorf("next take = %+v, %v; want only the new card", d, ok)
	}
}

func TestRetainedInsightsRunsEachKeepTheirAsksAndDeferredCards(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	Take(dir, s, acct, at)
	var big []Insight
	for i := range 10 {
		big = append(big, Insight{Title: fmt.Sprintf("Habit%02d", i), Recommendation: strings.Repeat("r", 900)})
	}
	if err := Deliver(dir, s, acct, []Notification{cards("run-a", time.Hour, big...)}); err != nil {
		t.Fatal(err)
	}
	first, ok := Take(dir, s, acct, at)
	if !ok || strings.Count(first.Context, "[HABIT]") == len(big) {
		t.Fatalf("want the budget to defer some of run-a's cards: %v", ok)
	}
	var asks []Insight
	for i := range 3 {
		asks = append(asks, Insight{Title: fmt.Sprintf("Ask%d", i), Recommendation: "r", Remediation: "x"})
	}
	if err := Deliver(dir, s, acct, []Notification{cards("run-b", 30*time.Minute, asks...)}); err != nil {
		t.Fatal(err)
	}
	seen := strings.Count(first.Context, "[HABIT]")
	gotAsks := 0
	for range 4 {
		d, ok := Take(dir, s, acct, at)
		if !ok {
			break
		}
		seen += strings.Count(d.Context, "[HABIT]")
		gotAsks += strings.Count(d.Context, "[ASK")
	}
	if seen != len(big) || gotAsks != len(asks) {
		t.Errorf("showed %d of run-a's %d deferred-or-shown cards and %d of run-b's %d asks", seen, len(big), gotAsks, len(asks))
	}
}

func TestEachInsightsRunHasItsOwnAskCap(t *testing.T) {
	var a, b []Insight
	for i := range maxAsks {
		a = append(a, Insight{Title: fmt.Sprintf("A%d", i), Recommendation: "r", Remediation: "x"})
	}
	for i := range 2 {
		b = append(b, Insight{Title: fmt.Sprintf("B%d", i), Recommendation: "r", Remediation: "x"})
	}
	d := Render([]Notification{cards("run-a", time.Hour, a...), cards("run-b", time.Minute, b...)}, nil, at)
	if got := strings.Count(d.Context, "[ASK"); got != maxAsks+len(b) {
		t.Errorf("showed %d asks, want %d: an earlier run's asks used up a later run's cap", got, maxAsks+len(b))
	}
}

func TestAKeptRunWithNothingToShowIsClosed(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	Take(dir, s, acct, at)
	if err := Deliver(dir, s, acct, []Notification{cards("run-empty", time.Hour, Insight{})}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, at); ok || !d.Empty() || d.Welcome {
		t.Fatalf("a run with nothing to show produced a section: %+v", d)
	}
	var shown shownFile
	if !read(s.path(dir, acct, kindShown), &shown) || !slices.Contains(shown.IDs, "run-empty") {
		t.Fatalf("shown = %+v; want the empty run closed", shown)
	}
	if err := Deliver(dir, s, acct, []Notification{cards("run-next", 10*time.Minute, Insight{Title: "Next", Recommendation: "r"})}); err != nil {
		t.Fatal(err)
	}
	if in, _ := ReadInbox(dir, s, acct); !slices.Equal(ids(in.Notifications), []string{"run-next"}) {
		t.Errorf("inbox = %v; want the closed empty run gone", ids(in.Notifications))
	}
}

func TestAFetchedRunReplacesAStoredOneWithTheSameTime(t *testing.T) {
	got := Merge([]Notification{tips("p-b", PromptInsight{})}, []Notification{tips("p-a", PromptInsight{})}, nil)
	if !slices.Equal(ids(got), []string{"p-a"}) {
		t.Fatalf("merged = %v; want the fetched run", ids(got))
	}
}

func TestDeliverKeepsAnInboxItCannotRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file this user cannot read")
	}
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	kept := cards("run-0", 2*time.Hour, Insight{Title: "Kept", Recommendation: "r"})
	if err := Deliver(dir, s, acct, []Notification{kept}); err != nil {
		t.Fatal(err)
	}
	path := s.path(dir, acct, kindInbox)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	err := Deliver(dir, s, acct, []Notification{cards("run-1", time.Hour, Insight{Title: "T", Recommendation: "r"})})
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err == nil {
		t.Fatal("Deliver replaced an inbox it could not read")
	}
	if in, _ := ReadInbox(dir, s, acct); !slices.Equal(ids(in.Notifications), []string{"run-0"}) {
		t.Errorf("inbox = %v; want run-0 kept", ids(in.Notifications))
	}
}
