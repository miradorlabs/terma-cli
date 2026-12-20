package notifications

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseCommandMatchesOnlyTheWholePrompt(t *testing.T) {
	for prompt, want := range map[string]Command{
		"terma coach":                     {Verb: "help"},
		"  Terma Coach \n":                {Verb: "help"},
		"terma coach help":                {Verb: "help"},
		"terma coach on":                  {Verb: "on"},
		"TERMA  COACH  OFF":               {Verb: "off"},
		"terma coach snooze":              {Verb: "snooze"},
		"`terma coach snooze`":            {Verb: "snooze"},
		"\"terma coach off!\"":            {Verb: "off"},
		"terma coach nudges":              {Verb: "nudges"},
		"terma coach nudges quiet":        {Verb: "nudges", Level: NudgesQuiet},
		"Terma coach nudges Guide.":       {Verb: "nudges", Level: NudgesGuide},
		"terma coach nudges high":         {},
		"terma coach nudges loud":         {},
		"terma coach snooze 1h":           {},
		"terma coach off please":          {},
		"terma coach is broken, fix it":   {},
		"please terma coach off":          {},
		"/terma coach off":                {},
		"terma off":                       {},
		"terma on":                        {},
		"terma snooze":                    {},
		"terma status":                    {},
		"terma":                           {},
		"coach off":                       {},
		"terma coach off\nand go on":      {},
		"terminal coach off":              {},
		"terma. coach off":                {},
		"terma coach stop":                {},
		"terma coach mute":                {},
		"terma coach status please later": {},
	} {
		got, ok := ParseCommand(prompt)
		if ok != (want.Verb != "") || got != want {
			t.Errorf("ParseCommand(%q) = %+v, %v; want %+v", prompt, got, ok, want)
		}
	}
}

func TestCoachCommandsTurnTheCoachOnAndOff(t *testing.T) {
	dir := t.TempDir()
	run := func(c Command, now time.Time) string {
		t.Helper()
		msg, err := c.Run(dir, now, nil, InAgent)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	if got := run(Command{Verb: "help"}, at); !strings.HasPrefix(got, "Terma coach is off.\n\n") || !strings.Contains(got, "- `terma coach nudges <level>`: ") {
		t.Errorf("menu before opting in = %q", got)
	}
	if got := run(Command{Verb: "snooze"}, at); !strings.HasPrefix(got, "Terma coach is off, so there is nothing to pause.") || Enabled(dir) {
		t.Errorf("snooze before opting in = %q, enabled %v", got, Enabled(dir))
	}
	if _, err := os.Stat(mutePath(dir)); !os.IsNotExist(err) {
		t.Errorf("a snooze before opting in wrote the mute file: %v", err)
	}
	if got := run(Command{Verb: "on"}, at); got != "Terma coach is on (experimental). Type `terma coach` to see its options." || !Enabled(dir) {
		t.Errorf("on = %q, enabled %v", got, Enabled(dir))
	}
	if got := run(Command{Verb: "help"}, at); !strings.HasPrefix(got, "Terma coach is on, nudges: Guide me.\n\n") {
		t.Errorf("menu = %q", got)
	}
	if got := run(Command{Verb: "snooze"}, at); got != "Terma coach paused until Wed Dec 9 00:00. Type `terma coach on` to resume sooner." {
		t.Errorf("snooze = %q", got)
	}
	if m := ReadMute(dir); !m.Active(at.Add(11*time.Hour)) || m.Active(at.Add(12*time.Hour)) {
		t.Errorf("a snooze until tomorrow = %+v", m)
	}
	if got := run(Command{Verb: "help"}, at.Add(2*time.Minute)); !strings.HasPrefix(got, "Terma coach is paused until Wed Dec 9 00:00.") {
		t.Errorf("menu while snoozed = %q", got)
	}
	if got := run(Command{Verb: "on"}, at.Add(30*time.Minute)); !strings.HasPrefix(got, "Terma coach is on (experimental)") {
		t.Errorf("on while snoozed = %q", got)
	}
	if m := ReadMute(dir); m.Active(at.Add(30*time.Minute)) || !m.silenced(at.Add(29*time.Minute)) {
		t.Errorf("after on = %+v; want the snooze over and what came before it silenced", m)
	}
	if got := run(Command{Verb: "off"}, at.Add(time.Hour)); got != "Terma coach is off. Type `terma coach on` to turn it back on." || Enabled(dir) {
		t.Errorf("off = %q, enabled %v", got, Enabled(dir))
	}
	if err := DefaultOn(dir, at.Add(2*time.Hour)); err != nil || Enabled(dir) {
		t.Errorf("DefaultOn after off = %v, enabled %v; want off to stick", err, Enabled(dir))
	}
	if got := run(Command{Verb: "help"}, at.Add(time.Hour)); !strings.HasPrefix(got, "Terma coach is off.") {
		t.Errorf("menu after opting out = %q", got)
	}
	if got, _ := (Command{Verb: "help"}).Run(dir, at, func(string) string { return "off" }, InAgent); !strings.Contains(got, CoachEnv+"=off is set") {
		t.Errorf("menu with the env override = %q", got)
	}
	if got, _ := (Command{Verb: "on"}).Run(dir, at, func(string) string { return "off" }, InAgent); !strings.Contains(got, "stays off until it is removed") {
		t.Errorf("on with the env override = %q", got)
	}
	if _, active := Active(dir, at.Add(3*time.Hour)); !active {
		t.Errorf("on after off is not active")
	}
}

func TestDefaultOnOptsAFreshMachineIn(t *testing.T) {
	dir := t.TempDir()
	if err := DefaultOn(dir, at); err != nil || !Enabled(dir) {
		t.Fatalf("DefaultOn = %v, enabled %v", err, Enabled(dir))
	}
	if Nudges(dir) != NudgesGuide {
		t.Errorf("default nudges = %q, want %q", Nudges(dir), NudgesGuide)
	}
}

func TestNudgesCommandShowsAndSetsTheLevel(t *testing.T) {
	dir := t.TempDir()
	got, err := (Command{Verb: "nudges"}).Run(dir, at, nil, InShell)
	if err != nil || !strings.HasPrefix(got, "Terma coach nudges: Guide me.\n\n  terma coach nudges guide") {
		t.Fatalf("nudges = %q, %v", got, err)
	}
	if got, err := (Command{Verb: "nudges", Level: NudgesQuiet}).Run(dir, at, nil, InAgent); err != nil || got != "Terma coach nudges set to Quiet." || Nudges(dir) != NudgesQuiet {
		t.Errorf("nudges quiet = %q, %v, level %q", got, err, Nudges(dir))
	}
}

func TestWithoutOptInATakeWritesAndShowsNothing(t *testing.T) {
	dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
	if err := Deliver(dir, s, acct, []Notification{score("run", 70, nil, -time.Minute)}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if d, ok := Take(dir, s, acct, at); ok || d.Welcome {
			t.Fatalf("showed without opt-in: %+v", d)
		}
	}
	Drop(dir, s, acct, at)
	if _, err := os.Stat(s.subPath(dir)); !os.IsNotExist(err) {
		t.Errorf("wrote a subscription without opt-in: %v", err)
	}
	if subs := Subscriptions(dir, at, time.Hour); len(subs) != 0 {
		t.Errorf("subscriptions = %+v", subs)
	}
	if _, err := os.Stat(filepath.Join(Dir(dir), welcomeFile)); !os.IsNotExist(err) {
		t.Errorf("claimed the welcome without opt-in: %v", err)
	}
}

func TestEnvMuted(t *testing.T) {
	for v, want := range map[string]bool{"off": true, " OFF ": true, "": false, "on": false, "0": false} {
		if got := EnvMuted(func(string) string { return v }); got != want {
			t.Errorf("EnvMuted(%q) = %v", v, got)
		}
	}
	if EnvMuted(nil) {
		t.Error("a nil getenv muted")
	}
}

func TestMuteDropsCardsInsteadOfHoldingThem(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	if _, err := (Command{Verb: "snooze"}).Run(dir, at, nil, InAgent); err != nil {
		t.Fatal(err)
	}
	deliver := func(n Notification) {
		t.Helper()
		if err := Deliver(dir, s, acct, []Notification{n}); err != nil {
			t.Fatal(err)
		}
	}
	deliver(score("while-prompting", 60, nil, -time.Minute))
	if d, ok := Take(dir, s, acct, at.Add(2*time.Minute)); ok {
		t.Fatalf("showed while muted: %+v", d)
	}
	deliver(cards("while-idle", -10*time.Minute, Insight{Title: "Idle", Recommendation: "r"}))
	if _, err := (Command{Verb: "on"}).Run(dir, at.Add(time.Hour), nil, InAgent); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, at.Add(time.Hour)); ok {
		t.Fatalf("showed a card from the mute window after unmuting: %+v", d)
	}
	deliver(score("after", 80, nil, -2*time.Hour))
	d, ok := Take(dir, s, acct, at.Add(2*time.Hour))
	if !ok || !strings.Contains(d.Context, "Session score 80") || strings.Contains(d.Context, "Idle") || strings.Contains(d.Context, "score 60") {
		t.Errorf("after unmuting = %+v, %v; want only the new run", d, ok)
	}
}

func TestDropMarksPendingShownWithoutShowingIt(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	if err := Deliver(dir, s, acct, []Notification{score("r", 60, nil, 0)}); err != nil {
		t.Fatal(err)
	}
	Drop(dir, s, acct, at)
	if d, ok := Take(dir, s, acct, at); ok {
		t.Errorf("a dropped run came back: %+v", d)
	}
}

func TestAMutedTakeKeepsOnlyRunsStillInTheInbox(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	if _, err := (Command{Verb: "snooze"}).Run(dir, at, nil, InAgent); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := Deliver(dir, s, acct, []Notification{score(fmt.Sprint("run-", i), 60, nil, -time.Duration(i+1)*time.Minute)}); err != nil {
			t.Fatal(err)
		}
		Take(dir, s, acct, at.Add(10*time.Minute))
	}
	var shown shownFile
	if !read(s.path(dir, acct, kindShown), &shown) || len(shown.IDs) != 1 || shown.IDs[0] != "run-4" {
		t.Errorf("shown = %+v; want only the run still in the inbox", shown)
	}
}

func TestAnIdleSessionGetsNothingFromAnEarlierMute(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	run := func(c Command, now time.Time) {
		t.Helper()
		if _, err := c.Run(dir, now, nil, InAgent); err != nil {
			t.Fatal(err)
		}
	}
	if err := Deliver(dir, s, acct, []Notification{tips("before", PromptInsight{Title: "Before", Tip: "t"})}); err != nil {
		t.Fatal(err)
	}
	run(Command{Verb: "snooze"}, at.Add(time.Minute))
	if err := Deliver(dir, s, acct, []Notification{cards("first", -30*time.Minute, Insight{Title: "First", Recommendation: "r"})}); err != nil {
		t.Fatal(err)
	}
	run(Command{Verb: "snooze"}, at.Add(3*time.Hour))
	if d, ok := Take(dir, s, acct, at.Add(5*time.Hour)); ok {
		t.Errorf("showed a run from before the last mute ended: %+v", d)
	}
}

func TestTheFirstSectionOnAMachineGetsTheWelcomeOnce(t *testing.T) {
	dir := optedIn(t)
	a, b := Session{Harness: "agent", ID: "sess-a"}, Session{Harness: "other", ID: "sess-b"}
	for _, s := range []Session{a, b} {
		if _, ok := Take(dir, s, acct, at); ok {
			t.Fatal("a fresh session showed notifications")
		}
	}
	if d, ok := Take(dir, a, acct, at); ok || d.Welcome {
		t.Fatalf("an empty inbox took the welcome: %+v", d)
	}
	if _, err := (Command{Verb: "off"}).Run(dir, at, nil, InAgent); err != nil {
		t.Fatal(err)
	}
	if err := Deliver(dir, a, acct, []Notification{score("muted", 60, nil, -time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, a, acct, at.Add(2*time.Minute)); ok || d.Welcome {
		t.Fatalf("a muted take took the welcome: %+v", d)
	}
	if _, err := (Command{Verb: "on"}).Run(dir, at.Add(3*time.Minute), nil, InAgent); err != nil {
		t.Fatal(err)
	}
	for i, s := range []Session{a, b} {
		if err := Deliver(dir, s, acct, []Notification{score(fmt.Sprint("run-", i), 70, nil, -time.Hour)}); err != nil {
			t.Fatal(err)
		}
		d, ok := Take(dir, s, acct, at.Add(2*time.Hour))
		if !ok || d.Welcome != (i == 0) {
			t.Errorf("section %d: taken %v, welcome %v; want the welcome on the first only", i, ok, d.Welcome)
		}
		wrapped := Wrap("intro", d)
		if want := map[bool]string{true: Welcome, false: MuteHint}[i == 0]; !strings.HasSuffix(wrapped, "\n\nClosing line: "+want) {
			t.Errorf("section %d closes with %q", i, wrapped[strings.LastIndex(wrapped, "\n"):])
		}
	}
}

func TestATurnWithNothingToShowGetsNoSectionOrClosingLine(t *testing.T) {
	dir := optedIn(t)
	s := Session{Harness: "agent", ID: "sess-a"}
	Take(dir, s, acct, at)
	if err := Deliver(dir, s, acct, []Notification{{ID: "bare", Type: TypeSessionScore, CreatedAt: at.Add(time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, at.Add(time.Hour)); ok || !d.Empty() || d.Welcome {
		t.Fatalf("a run with nothing to render produced a section: %+v", d)
	}
	if err := Deliver(dir, s, acct, []Notification{score("real", 70, nil, -time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, at.Add(2*time.Hour)); !ok || !d.Welcome {
		t.Errorf("the first real section lost the welcome to an empty turn: %+v", d)
	}
}

func TestOnWhileAlreadyOnKeepsUnseenCards(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	Take(dir, s, acct, at)
	if err := Deliver(dir, s, acct, []Notification{score("waiting", 70, nil, -time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, err := (Command{Verb: "on"}).Run(dir, at.Add(time.Hour), nil, InAgent); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, at.Add(time.Hour)); !ok || !strings.Contains(d.Context, "Session score 70") {
		t.Errorf("a second terma coach on dropped an unseen card: %+v, %v", d, ok)
	}
}

func TestNudgesSetting(t *testing.T) {
	dir := t.TempDir()
	if got := Nudges(dir); got != NudgesGuide {
		t.Fatalf("default Nudges = %q, want %q", got, NudgesGuide)
	}
	for in, want := range map[string]string{
		NudgesGuide:    "Guide me",
		NudgesBalanced: "Balanced",
		NudgesQuiet:    "Quiet",
		"":             "Guide me",
		"unknown":      "Guide me",
	} {
		if got := NudgesLabel(in); got != want {
			t.Errorf("NudgesLabel(%q) = %q, want %q", in, got, want)
		}
	}
	if err := SetNudges(dir, "bogus"); err == nil || !strings.Contains(err.Error(), NudgesGuide) || !strings.Contains(err.Error(), NudgesBalanced) || !strings.Contains(err.Error(), NudgesQuiet) {
		t.Fatalf("SetNudges(bogus) = %v", err)
	}
	for _, alias := range []string{"high", "medium", "low"} {
		if err := SetNudges(dir, alias); err == nil {
			t.Errorf("SetNudges(%q) accepted a removed alias", alias)
		}
	}
	if err := SetNudges(dir, " QUIET "); err != nil {
		t.Fatalf("SetNudges(QUIET) = %v", err)
	}
	if got := Nudges(dir); got != NudgesQuiet {
		t.Fatalf("stored Nudges = %q, want %q", got, NudgesQuiet)
	}
	if err := os.WriteFile(nudgesPath(dir), []byte(`{bad`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Nudges(dir); got != NudgesGuide {
		t.Fatalf("corrupt file = %q, want %q", got, NudgesGuide)
	}
	if _, err := (Command{Verb: "on"}).Run(dir, at, nil, InAgent); err != nil {
		t.Fatal(err)
	}
	if err := SetNudges(dir, NudgesQuiet); err != nil {
		t.Fatal(err)
	}
	if got, err := (Command{Verb: "help"}).Run(dir, at, nil, InAgent); err != nil || !strings.HasPrefix(got, "Terma coach is on, nudges: Quiet.") {
		t.Fatalf("menu with stored quiet = %q, %v", got, err)
	}
}
