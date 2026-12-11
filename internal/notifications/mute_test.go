package notifications

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseCommandMatchesOnlyTheWholePrompt(t *testing.T) {
	for prompt, want := range map[string]Command{
		"terma off":                      {Verb: "off"},
		"  Terma ON \n":                  {Verb: "on"},
		"terma status":                   {Verb: "status"},
		"terma stop":                     {Verb: "off"},
		"Terma Mute":                     {Verb: "off"},
		"terma mute 1h":                  {},
		"terma snooze":                   {Verb: "snooze", Snooze: "today"},
		"TERMA  SNOOZE 1h":               {Verb: "snooze", Snooze: "1h"},
		"terma snooze today":             {Verb: "snooze", Snooze: "today"},
		"terma snooze 1w":                {Verb: "snooze", Snooze: "1w"},
		"terma off please":               {},
		"please terma off":               {},
		"terma snooze 2h":                {},
		"terma snooze 1h now":            {},
		"/terma off":                     {},
		"terma":                          {},
		"turn terma off":                 {},
		"terma off\nand go on":           {},
		"Terma snooze.":                  {Verb: "snooze", Snooze: "today"},
		"`terma snooze`":                 {Verb: "snooze", Snooze: "today"},
		"\"terma off!\"":                 {Verb: "off"},
		"Terminal snooze.":               {Verb: "snooze", Snooze: "today"},
		"terminal on":                    {Verb: "on"},
		"terminal snooze is not working": {},
		"terma. off":                     {},
	} {
		got, ok := ParseCommand(prompt)
		if ok != (want.Verb != "") || got != want {
			t.Errorf("ParseCommand(%q) = %+v, %v; want %+v", prompt, got, ok, want)
		}
	}
}

func TestMuteCommandsSayHowToUndoThem(t *testing.T) {
	dir := t.TempDir()
	run := func(c Command, now time.Time) string {
		t.Helper()
		msg, err := c.Run(dir, now, false, InAgent)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	if got := run(Command{Verb: "status"}, at); got != "Terma notifications are on. To mute them, type `terma snooze` (until tomorrow) or `terma off`." {
		t.Errorf("status = %q", got)
	}
	if got := run(Command{Verb: "snooze", Snooze: "today"}, at); got != "Terma notifications muted until Wed Dec 9 00:00. Type `terma on` to resume sooner." {
		t.Errorf("snooze = %q", got)
	}
	if m := ReadMute(dir); !m.Active(at.Add(11*time.Hour)) || m.Active(at.Add(12*time.Hour)) {
		t.Errorf("a snooze until tomorrow = %+v", m)
	}
	if got := run(Command{Verb: "snooze", Snooze: "1h"}, at.Add(time.Minute)); !strings.Contains(got, "until Tue Dec 8 13:01") {
		t.Errorf("a second snooze = %q, %+v", got, ReadMute(dir))
	}
	if got := run(Command{Verb: "off"}, at.Add(2*time.Minute)); got != "Terma notifications are off. If you ever want them back, type `terma on`." {
		t.Errorf("off = %q", got)
	}
	if m := ReadMute(dir); !m.Active(at.AddDate(1, 0, 0)) {
		t.Errorf("off = %+v", m)
	}
	if got := run(Command{Verb: "status"}, at.Add(time.Hour)); !strings.Contains(got, "are off") {
		t.Errorf("status while off = %q", got)
	}
	if got := run(Command{Verb: "on"}, at.Add(time.Hour)); got != "Terma notifications are on." {
		t.Errorf("on = %q", got)
	}
	if m := ReadMute(dir); m.Active(at.Add(time.Hour)) || !m.silenced(at.Add(30*time.Minute)) || m.silenced(at.Add(time.Hour)) {
		t.Errorf("after on = %+v; want the mute over and what came before it silenced", m)
	}
	if got, _ := (Command{Verb: "status"}).Run(dir, at, true, InAgent); !strings.Contains(got, MuteEnv+"=off is set") {
		t.Errorf("status with the env override = %q", got)
	}
	if got, _ := (Command{Verb: "on"}).Run(dir, at, true, InAgent); !strings.Contains(got, "stay off until it is removed") {
		t.Errorf("on with the env override = %q", got)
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
	dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	if _, err := (Command{Verb: "off"}).Run(dir, at, false, InAgent); err != nil {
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
	if _, err := (Command{Verb: "on"}).Run(dir, at.Add(time.Hour), false, InAgent); err != nil {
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
	dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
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
	dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	if _, err := (Command{Verb: "off"}).Run(dir, at, false, InAgent); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := Deliver(dir, s, acct, []Notification{score(fmt.Sprint("run-", i), 60, nil, -time.Duration(i+1)*time.Minute)}); err != nil {
			t.Fatal(err)
		}
		Take(dir, s, acct, at.Add(10*time.Minute))
	}
	var shown shownFile
	if !read(s.path(dir, kindShown), &shown) || len(shown.IDs) != 1 || shown.IDs[0] != "run-4" {
		t.Errorf("shown = %+v; want only the run still in the inbox", shown)
	}
}

func TestAnIdleSessionGetsNothingFromAnEarlierMute(t *testing.T) {
	dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	run := func(c Command, now time.Time) {
		t.Helper()
		if _, err := c.Run(dir, now, false, InAgent); err != nil {
			t.Fatal(err)
		}
	}
	if err := Deliver(dir, s, acct, []Notification{tips("before", PromptInsight{Title: "Before", Tip: "t"})}); err != nil {
		t.Fatal(err)
	}
	run(Command{Verb: "snooze", Snooze: "1h"}, at.Add(time.Minute))
	if err := Deliver(dir, s, acct, []Notification{cards("first", -30*time.Minute, Insight{Title: "First", Recommendation: "r"})}); err != nil {
		t.Fatal(err)
	}
	run(Command{Verb: "snooze", Snooze: "1h"}, at.Add(3*time.Hour))
	if d, ok := Take(dir, s, acct, at.Add(5*time.Hour)); ok {
		t.Errorf("showed a run from before the last mute ended: %+v", d)
	}
}

func TestTheFirstSectionOnAMachineGetsTheWelcomeOnce(t *testing.T) {
	dir := t.TempDir()
	a, b := Session{Harness: "agent", ID: "sess-a"}, Session{Harness: "other", ID: "sess-b"}
	for _, s := range []Session{a, b} {
		if _, ok := Take(dir, s, acct, at); ok {
			t.Fatal("a fresh session showed notifications")
		}
	}
	if d, ok := Take(dir, a, acct, at); ok || d.Welcome {
		t.Fatalf("an empty inbox took the welcome: %+v", d)
	}
	if _, err := (Command{Verb: "off"}).Run(dir, at, false, InAgent); err != nil {
		t.Fatal(err)
	}
	if err := Deliver(dir, a, acct, []Notification{score("muted", 60, nil, -time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, a, acct, at.Add(2*time.Minute)); ok || d.Welcome {
		t.Fatalf("a muted take took the welcome: %+v", d)
	}
	if _, err := (Command{Verb: "on"}).Run(dir, at.Add(3*time.Minute), false, InAgent); err != nil {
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
	dir := t.TempDir()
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
