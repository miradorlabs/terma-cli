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
		"terma off":                      {Verb: "off"},
		"  Terma ON \n":                  {Verb: "on"},
		"terma status":                   {Verb: "status"},
		"terma stats":                    {Verb: "stats"},
		"terma stats please":             {},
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
		"Terminal snooze.":               {},
		"terminal on":                    {},
		"terminal off":                   {},
		"`terminal off.`":                {},
		"terminal snooze is not working": {},
		"terma. off":                     {},
	} {
		got, ok := ParseCommand(prompt)
		if ok != (want.Verb != "") || got != want {
			t.Errorf("ParseCommand(%q) = %+v, %v; want %+v", prompt, got, ok, want)
		}
	}
}

func TestNotificationCommandsOptInAndOut(t *testing.T) {
	dir := t.TempDir()
	run := func(c Command, now time.Time) string {
		t.Helper()
		msg, err := c.Run(dir, now, nil, InAgent)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	const off = "Terma coach is off (experimental). Type `terma on` to turn it on."
	if got := run(Command{Verb: "status"}, at); got != off {
		t.Errorf("status before opting in = %q", got)
	}
	if got := run(Command{Verb: "snooze", Snooze: "today"}, at); got != off || Enabled(dir) {
		t.Errorf("snooze before opting in = %q, enabled %v", got, Enabled(dir))
	}
	if _, err := os.Stat(mutePath(dir)); !os.IsNotExist(err) {
		t.Errorf("a snooze before opting in wrote the mute file: %v", err)
	}
	if got := run(Command{Verb: "on"}, at); got != "Terma coach is on (experimental): short coaching lines in your agent's replies, from this machine only. Type `terma snooze` (until tomorrow) to pause it or `terma off` to turn it off." || !Enabled(dir) {
		t.Errorf("on = %q, enabled %v", got, Enabled(dir))
	}
	if got := run(Command{Verb: "status"}, at); got != "Terma coach is on (experimental). To pause it, type `terma snooze` (until tomorrow), or `terma off` to turn it off. Nudges: Balanced." {
		t.Errorf("status = %q", got)
	}
	if got := run(Command{Verb: "snooze", Snooze: "today"}, at); got != "Terma coach paused until Wed Dec 9 00:00. Type `terma on` to resume sooner." {
		t.Errorf("snooze = %q", got)
	}
	if m := ReadMute(dir); !m.Active(at.Add(11*time.Hour)) || m.Active(at.Add(12*time.Hour)) {
		t.Errorf("a snooze until tomorrow = %+v", m)
	}
	if got := run(Command{Verb: "snooze", Snooze: "1h"}, at.Add(time.Minute)); !strings.Contains(got, "until Tue Dec 8 13:01") {
		t.Errorf("a second snooze = %q, %+v", got, ReadMute(dir))
	}
	if got := run(Command{Verb: "status"}, at.Add(2*time.Minute)); !strings.Contains(got, "paused until Tue Dec 8 13:01") {
		t.Errorf("status while snoozed = %q", got)
	}
	if got := run(Command{Verb: "on"}, at.Add(30*time.Minute)); !strings.HasPrefix(got, "Terma coach is on (experimental)") {
		t.Errorf("on while snoozed = %q", got)
	}
	if m := ReadMute(dir); m.Active(at.Add(30*time.Minute)) || !m.silenced(at.Add(29*time.Minute)) {
		t.Errorf("after on = %+v; want the snooze over and what came before it silenced", m)
	}
	if got := run(Command{Verb: "off"}, at.Add(time.Hour)); got != "Terma coach is off. If you ever want it back, type `terma on`." || Enabled(dir) {
		t.Errorf("off = %q, enabled %v", got, Enabled(dir))
	}
	if got := run(Command{Verb: "off"}, at.Add(time.Hour)); !strings.HasPrefix(got, "Terma coach is off.") {
		t.Errorf("off twice = %q", got)
	}
	if got := run(Command{Verb: "status"}, at.Add(time.Hour)); got != off {
		t.Errorf("status after opting out = %q", got)
	}
	if got := run(Command{Verb: "snooze", Snooze: "1w"}, at.Add(time.Hour)); got != off {
		t.Errorf("snooze after opting out = %q", got)
	}
	if got, _ := (Command{Verb: "status"}).Run(dir, at, func(string) string { return "off" }, InAgent); !strings.Contains(got, CoachEnv+"=off is set") {
		t.Errorf("status with the env override = %q", got)
	}
	if got, _ := (Command{Verb: "on"}).Run(dir, at, func(string) string { return "off" }, InAgent); !strings.Contains(got, "stays off until it is removed") {
		t.Errorf("on with the env override = %q", got)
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
	if _, err := (Command{Verb: "snooze", Snooze: "1w"}).Run(dir, at, nil, InAgent); err != nil {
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
	if _, err := (Command{Verb: "snooze", Snooze: "1w"}).Run(dir, at, nil, InAgent); err != nil {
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
		t.Errorf("a second terma on dropped an unseen card: %+v, %v", d, ok)
	}
}

func TestNudgesSettingAndEnv(t *testing.T) {
	dir := t.TempDir()
	none := func(string) string { return "" }
	if got := Nudges(dir, none); got != NudgesBalanced {
		t.Fatalf("default Nudges = %q, want %q", got, NudgesBalanced)
	}
	for in, want := range map[string]string{
		NudgesGuide:    "Guide me",
		NudgesBalanced: "Balanced",
		NudgesQuiet:    "Quiet",
		"":             "Balanced",
		"unknown":      "Balanced",
	} {
		if got := NudgesLabel(in); got != want {
			t.Errorf("NudgesLabel(%q) = %q, want %q", in, got, want)
		}
	}
	if err := SetNudges(dir, "bogus"); err == nil || !strings.Contains(err.Error(), NudgesGuide) || !strings.Contains(err.Error(), NudgesBalanced) || !strings.Contains(err.Error(), NudgesQuiet) {
		t.Fatalf("SetNudges(bogus) = %v", err)
	}
	if err := SetNudges(dir, " GUIDE "); err != nil {
		t.Fatalf("SetNudges(GUIDE) = %v", err)
	}
	if got := Nudges(dir, nil); got != NudgesGuide {
		t.Fatalf("stored Nudges = %q, want %q", got, NudgesGuide)
	}
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == NudgesEnv {
				return v
			}
			return ""
		}
	}
	if got := Nudges(dir, env(" quiet ")); got != NudgesQuiet {
		t.Fatalf("env override = %q, want %q", got, NudgesQuiet)
	}
	if lv, ok := NudgesOverride(env(" QUIET ")); !ok || lv != NudgesQuiet {
		t.Fatalf("NudgesOverride(QUIET) = %q, %v", lv, ok)
	}
	if lv, ok := NudgesOverride(env("nope")); ok || lv != "" {
		t.Fatalf("NudgesOverride(nope) = %q, %v", lv, ok)
	}
	if got := Nudges(dir, env("nope")); got != NudgesGuide {
		t.Fatalf("invalid env with valid file = %q, want %q", got, NudgesGuide)
	}

	for alias, canonical := range map[string]string{"high": NudgesGuide, "medium": NudgesBalanced, "low": NudgesQuiet} {
		if lv, ok := NudgesOverride(env(alias)); !ok || lv != canonical {
			t.Errorf("env alias %q = %q, %v; want %q", alias, lv, ok, canonical)
		}
		if err := os.WriteFile(nudgesPath(dir), []byte(`{"level":"`+alias+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Nudges(dir, none); got != canonical {
			t.Errorf("file alias %q = %q, want %q", alias, got, canonical)
		}
		if err := SetNudges(dir, alias); err != nil {
			t.Fatalf("SetNudges(%q) = %v", alias, err)
		}
		data, err := os.ReadFile(nudgesPath(dir))
		if err != nil || !strings.Contains(string(data), `"`+canonical+`"`) {
			t.Errorf("SetNudges(%q) stored %q, want %q", alias, data, canonical)
		}
	}

	if err := os.WriteFile(nudgesPath(dir), []byte(`{"level":"unknown"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Nudges(dir, env("nope")); got != NudgesBalanced {
		t.Fatalf("invalid file and invalid env = %q, want %q", got, NudgesBalanced)
	}
	if err := os.WriteFile(nudgesPath(dir), []byte(`{bad`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Nudges(dir, none); got != NudgesBalanced {
		t.Fatalf("corrupt file = %q, want %q", got, NudgesBalanced)
	}

	if _, err := (Command{Verb: "on"}).Run(dir, at, nil, InAgent); err != nil {
		t.Fatal(err)
	}
	if err := SetNudges(dir, NudgesQuiet); err != nil {
		t.Fatal(err)
	}
	if got, err := (Command{Verb: "status"}).Run(dir, at, nil, InAgent); err != nil || !strings.HasSuffix(got, " Nudges: Quiet.") {
		t.Fatalf("status with stored quiet = %q, %v", got, err)
	}
	if got, err := (Command{Verb: "status"}).Run(dir, at, env("guide"), InAgent); err != nil || !strings.HasSuffix(got, " Nudges: Guide me.") {
		t.Fatalf("status with env guide = %q, %v", got, err)
	}
}
