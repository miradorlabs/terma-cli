package coach

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func packJSON(handle string, version int, habits ...Habit) []byte {
	data, _ := json.Marshal(HabitProfile{Handle: handle, Version: version, Habits: habits})
	return data
}

func usePacks(t *testing.T, conf FollowConfig, packs map[string][]byte) {
	t.Helper()
	confData, _ := json.Marshal(conf)
	fsys := fstest.MapFS{"follow.json": {Data: confData}, "packs": {Mode: os.ModeDir}}
	for h, data := range packs {
		fsys["packs/"+h+".json"] = &fstest.MapFile{Data: data}
	}
	restore, err := UsePacks(fsys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
}

var adaLin = map[string][]byte{
	"ada": packJSON("ada", 1, Habit{"repro-first", "reproduces the bug in a failing test before fixing it"}, Habit{"small-pr", "keeps each change under 200 lines"}),
	"lin": packJSON("lin", 3, Habit{"read-logs", "reads the newest log lines before guessing"}),
}

func sessionFor(t *testing.T, dir, id string) Session {
	t.Helper()
	optIn(t, dir, time.Unix(1_799_000_000, 0))
	s, ok := Open(dir, func(string) string { return "" }, prof.Harness, id, time.Unix(1_800_000_000, 0))
	if !ok {
		t.Fatal("Open refused a valid session")
	}
	return s
}

func TestFollowAddsHabitsAndUnfollowRestoresTheBase(t *testing.T) {
	usePacks(t, FollowConfig{MaxHabits: 8, MaxChars: 600}, adaLin)
	dir := t.TempDir()
	s := sessionFor(t, dir, "sess-1")
	base := s.renderCore(Load(dir), prof)
	if err := Follow(dir, "@Ada"); err != nil {
		t.Fatal(err)
	}
	if err := Follow(dir, "lin"); err != nil {
		t.Fatal(err)
	}
	if err := Follow(dir, "nobody"); err == nil {
		t.Fatal("followed an unknown handle")
	}
	d := Load(dir)
	if got := Following(dir); len(got) != 2 || got[0] != "ada" || got[1] != "lin" || !strings.HasPrefix(d.ID, "default+follows-") {
		t.Fatalf("pack = %q, following %v", d.ID, got)
	}
	core := s.renderCore(d, prof)
	for _, want := range []string{"Habits from people you follow:", "@ada normally reproduces the bug", "@ada normally keeps each change", "@lin normally reads the newest log lines", "Never force one"} {
		if !strings.HasPrefix(core, base) || !strings.Contains(core, want) {
			t.Fatalf("core lacks %q:\n%s", want, core)
		}
	}
	if err := Unfollow(dir, "ada"); err != nil {
		t.Fatal(err)
	}
	if err := Unfollow(dir, "lin"); err != nil || s.renderCore(Load(dir), prof) != base {
		t.Fatalf("unfollow: %v", err)
	}
	dev := t.TempDir()
	if err := os.WriteFile(filepath.Join(dev, "coach.md"), liveDoc("5", "DEVPACK"), 0o600); err != nil {
		t.Fatal(err)
	}
	if d, err := UsePack(dir, dev); err != nil || d.Version != 5 || Load(dir).Version != 5 {
		t.Fatalf("dev pack: %v", err)
	}
	if err := ResetPack(dir); err != nil || Load(dir).ID != DefaultID {
		t.Fatalf("reset: %v %q", err, Load(dir).ID)
	}
}

func TestNudgeRecordsCarryThePackAndOutcome(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	s.Prompt(prof, "add a retry to the upload client")
	fail := Call{Tool: "Bash", Shape: "npm test", Failed: true, Error: "Exit code 1 at /tmp/x.js:12"}
	s.Observe(fail, fail, fail)
	if out := s.Take(prof); !strings.Contains(out, "has failed 3 times") || !strings.Contains(out, MuteHint) {
		t.Fatalf("nudge = %q", out)
	}
	if reason := s.Stop("All done.", false, nil); reason == "" {
		t.Fatal("no backstop")
	}
	if reason := s.Stop("> **Terma suggestion · Fix repeated tool failures:** add x", true, nil); reason != "" {
		t.Fatalf("second stop = %q", reason)
	}
	s.Observe(fail)
	RecordCommand(dir, prof.Harness, s.ID, "snooze", s.Now.Add(time.Minute))
	recs := ReadRecords(dir)
	data, _ := os.ReadFile(MetricsPath(dir))
	if strings.Contains(string(data), "npm") || strings.Contains(string(data), "retry") {
		t.Fatalf("metrics hold text: %s", data)
	}
	stats, _ := Summarize(recs)
	var fails KindStats
	for _, k := range stats {
		if k.Kind == kindFail {
			fails = k
		}
	}
	if fails.Nudges < 1 || fails.Emitted != 1 || fails.Silenced < 1 || fails.Watched < 1 || fails.Helped != 0 {
		t.Fatalf("stats = %+v (records %+v)", fails, recs)
	}
	for _, r := range recs {
		if r.Event == EventNudge && (r.Pack != Load(dir).ID || !strings.HasPrefix(r.Pack, "default+follows-") || r.PackVersion != Embedded().Version) {
			t.Fatalf("nudge record lacks the pack: %+v", r)
		}
	}
	if !strings.Contains(FormatStats(stats, TokenStats{}), "helped") {
		t.Fatal("stats table lacks the helped column")
	}
}

func TestNudgeRecordCarriesItsOwnInjectedTokens(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	s.Prompt(prof, "rename the upload client")
	s.Observe(Call{Tool: "Edit", Shape: "/a.go", Edit: true})
	out := s.Take(prof)
	for _, r := range ReadRecords(dir) {
		if r.Event == EventNudge && r.Kind == kindBigTurn {
			if r.InjectedTokens == 0 || r.InjectedTokens != EstimateTokens(out) {
				t.Fatalf("bigturn injected_tokens_est = %d, want %d", r.InjectedTokens, EstimateTokens(out))
			}
			stats, _ := Summarize(ReadRecords(dir))
			if !strings.Contains(FormatStats(stats, TokenStats{}), "~"+strconv.Itoa(r.InjectedTokens)) {
				t.Fatalf("stats lack the per-nudge tokens:\n%s", FormatStats(stats, TokenStats{}))
			}
			return
		}
	}
	t.Fatal("no bigturn nudge record")
}

func TestTheoIsFollowedByDefaultUntilUnfollowed(t *testing.T) {
	dir := t.TempDir()
	s := sessionFor(t, dir, "sess-1")
	withDefault := Load(dir)
	if got := Following(dir); len(got) != 1 || got[0] != "theo" || withDefault.ID == DefaultID {
		t.Fatalf("fresh state follows %v, pack %q", got, withDefault.ID)
	}
	core := s.renderCore(withDefault, prof)
	for _, want := range []string{"@theo normally writes a 3-line plan", "@theo normally runs the narrowest test", "@theo normally asks one question about scope", "Never force one"} {
		if !strings.Contains(core, want) {
			t.Fatalf("start rules lack %q:\n%s", want, core)
		}
	}
	if err := Unfollow(dir, "@theo"); err != nil {
		t.Fatal(err)
	}
	if got := Following(dir); len(got) != 0 || Load(dir).ID != DefaultID {
		t.Fatalf("after unfollow: %v %q", got, Load(dir).ID)
	}
	if data, _ := os.ReadFile(followPath(dir)); string(data) != "-theo\n" {
		t.Fatalf("opt-out not stored: %q", data)
	}
	if err := Follow(dir, "theo"); err != nil {
		t.Fatal(err)
	}
	if got := Following(dir); len(got) != 1 || got[0] != "theo" {
		t.Fatalf("after re-follow: %v", got)
	}
	if _, err := os.Stat(followPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("re-following a default should leave no state: %v", err)
	}
}

func TestAtAndBareHandleResolveToTheSameFollow(t *testing.T) {
	usePacks(t, FollowConfig{MaxHabits: 8, MaxChars: 600}, adaLin)
	for _, pair := range [][2]string{{"@lin", "lin"}, {"lin", "@lin"}, {"@Lin", "lin"}} {
		dir := t.TempDir()
		if err := Follow(dir, pair[1]); err != nil || len(Following(dir)) != 1 || Following(dir)[0] != "lin" {
			t.Fatalf("follow %q: %v %v", pair[1], err, Following(dir))
		}
		if err := Unfollow(dir, pair[0]); err != nil || len(Following(dir)) != 0 {
			t.Fatalf("unfollow %q: %v %v", pair[0], err, Following(dir))
		}
	}
}

func TestStaleFollowEntriesAreIgnored(t *testing.T) {
	usePacks(t, FollowConfig{Defaults: []string{"ada", "gone"}, MaxHabits: 8, MaxChars: 600}, adaLin)
	for _, body := range []string{"sam\n", "-sam\n", "sam\n-sam\nnobody\nBAD!\n"} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Dir(followPath(dir)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(followPath(dir), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Following(dir); len(got) != 1 || got[0] != "ada" {
			t.Fatalf("%q: following %v", body, got)
		}
		if err := Unfollow(dir, "sam"); err != nil {
			t.Fatalf("%q: unfollow sam: %v", body, err)
		}
		if err := Unfollow(dir, "ada"); err != nil || len(Following(dir)) != 0 {
			t.Fatalf("%q: unfollow ada: %v %v", body, err, Following(dir))
		}
	}
}

func TestNudgesNeverCarryASpecificHabit(t *testing.T) {
	usePacks(t, FollowConfig{Defaults: []string{"ada", "lin"}, MaxHabits: 8, MaxChars: 600}, adaLin)
	dir := t.TempDir()
	s := sessionFor(t, dir, "sess-1")
	s.Start(prof)
	s.Prompt(prof, "rename the upload client")
	s.Observe(Call{Tool: "Edit", Shape: "/a.go", Edit: true})
	out := s.Take(prof)
	if !strings.Contains(out, "Terma check-in") || !strings.Contains(out, "genuinely fits") {
		t.Fatalf("bigturn nudge = %q", out)
	}
	for _, habit := range []string{"@ada", "@lin", "reproduces the bug", "reads the newest log"} {
		if strings.Contains(out, habit) {
			t.Fatalf("nudge names a habit %q:\n%s", habit, out)
		}
	}
	s.Interrupted()
	if out := s.Prompt(prof, "no, only the download client"); strings.Contains(out, "@ada") || strings.Contains(out, "@lin") || !strings.Contains(out, "stopped your last turn") {
		t.Fatalf("interrupt nudge = %q", out)
	}
}

func TestAnyFollowedHandleCreditsItsHabit(t *testing.T) {
	usePacks(t, FollowConfig{Defaults: []string{"ada", "lin"}, MaxHabits: 8, MaxChars: 600}, adaLin)
	dir := t.TempDir()
	s := sessionFor(t, dir, "sess-1")
	s.Start(prof)
	s.Prompt(prof, "fix the upload crash")
	s.Stop("Fixed.\n\n> **Terma check-in:** clean fix. @ada normally reproduces the bug in a failing test before fixing it — worth it here.", false, nil)
	s.Prompt(prof, "and the download crash")
	s.Stop("Fixed.\n\n> **Terma tip:** @lin normally reads the newest log lines first; @nobody normally guesses.", false, nil)
	RecordCommand(dir, prof.Harness, s.ID, "snooze", s.Now.Add(time.Minute))
	_, tok := Summarize(ReadRecords(dir))
	if len(tok.Habits) != 2 || tok.Habits[0].Author != "ada" || tok.Habits[0].Habit != "repro-first" || tok.Habits[1].Author != "lin" ||
		tok.Habits[1].Habit != "read-logs" || tok.Habits[0].Used != 1 || tok.Habits[0].Silenced != 1 || tok.Habits[0].Tokens == 0 {
		t.Fatalf("habit rows = %+v", tok.Habits)
	}
	out := FormatStats(Summarize(ReadRecords(dir)))
	if !strings.Contains(out, "@ada\n  repro-first") || !strings.Contains(out, "@lin\n  read-logs") || strings.Contains(out, "nobody") {
		t.Fatalf("stats = %s", out)
	}
}

func TestHundredsOfFollowsStayWithinTheBudgetAndRotate(t *testing.T) {
	packs := map[string][]byte{}
	var handles []string
	for i := range 200 {
		h := "dev" + strconv.Itoa(i)
		handles = append(handles, h)
		packs[h] = packJSON(h, 1, Habit{"a", "writes down habit number " + strconv.Itoa(i) + " before it starts"}, Habit{"b", "shares one shared habit"})
	}
	conf := FollowConfig{Defaults: handles, MaxHabits: 8, MaxChars: 600}
	usePacks(t, conf, packs)
	dir := t.TempDir()
	if len(Following(dir)) != 200 {
		t.Fatalf("following %d", len(Following(dir)))
	}
	d := Load(dir)
	seen := map[string]bool{}
	for _, id := range []string{"sess-1", "sess-2", "sess-3", "sess-4"} {
		picks := d.pickHabits(id)
		chars := 0
		for _, p := range picks {
			chars += len(normally(p.Author, p.Habit))
		}
		if len(picks) == 0 || len(picks) > conf.MaxHabits || chars > conf.MaxChars {
			t.Fatalf("%s: %d habits, %d chars", id, len(picks), chars)
		}
		text := d.followsText(id)
		if text != d.followsText(id) {
			t.Fatalf("%s: picks are not stable", id)
		}
		if strings.Count(text, "shares one shared habit") > 1 {
			t.Fatalf("%s: duplicate habit text:\n%s", id, text)
		}
		seen[text] = true
	}
	if len(seen) < 3 {
		t.Fatalf("rotation shows the same habits to every session: %d distinct", len(seen))
	}
}

func TestOnlyCodeEditsCountAsUntested(t *testing.T) {
	for path, code := range map[string]bool{"/r/main.go": true, "/r/Makefile": true, "/r/docs/pr-body.md": false, "/r/README": false,
		"notes.TXT": false, "/r/LICENSE": false, "/r/app.tsx": true, "/r/img/logo.svg": false, "": true} {
		if CodeFile(path) != code && path != "" {
			t.Errorf("CodeFile(%q) = %v", path, !code)
		}
	}
	for name, tc := range map[string]struct {
		calls []Call
		nudge bool
	}{
		"code edit":                   {[]Call{{Tool: "Edit", Shape: "/r/a.go", Edit: true}}, true},
		"markdown only":               {[]Call{{Tool: "Write", Shape: "/tmp/pr-body.md", Edit: true}}, false},
		"patch touching docs only":    {[]Call{{Tool: "apply_patch", Shape: "*** Begin Patch", Files: []string{"docs/a.md", "CHANGELOG.md"}, Edit: true}}, false},
		"patch touching code and doc": {[]Call{{Tool: "apply_patch", Files: []string{"docs/a.md", "a.go"}, Edit: true}}, true},
		"unknown path counts as code": {[]Call{{Tool: "Edit", Edit: true}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := sessionFor(t, dir, "sess-1")
			s.Start(prof)
			s.Prompt(prof, "update the thing")
			s.Observe(tc.calls...)
			s.Take(prof)
			s.Stop("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false, nil)
			out := s.Prompt(prof, "next thing please")
			if got := strings.Contains(out, "without running a test"); got != tc.nudge {
				t.Fatalf("no-test nudge = %v, want %v:\n%s", got, tc.nudge, out)
			}
		})
	}
}
