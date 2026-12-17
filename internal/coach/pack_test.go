package coach

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func withoutDefaultFollows(t *testing.T) {
	t.Helper()
	saved := DefaultFollows
	DefaultFollows = nil
	t.Cleanup(func() { DefaultFollows = saved })
}

func TestFollowAddsHabitsAndUnfollowRestoresTheBase(t *testing.T) {
	dir := t.TempDir()
	withoutDefaultFollows(t)
	base := render(Load(dir), prof, SectionCore)
	if err := Follow(dir, "@Theo"); err != nil {
		t.Fatal(err)
	}
	if err := Follow(dir, "nobody"); err == nil {
		t.Fatal("followed an unknown handle")
	}
	d := Load(dir)
	if d.ID != "default+theo@1" || len(Following(dir)) != 1 {
		t.Fatalf("pack = %q, following %v", d.ID, Following(dir))
	}
	if core := render(d, prof, SectionCore); !strings.HasPrefix(core, base) || !strings.Contains(core, "Habits from @theo (you follow them)") {
		t.Fatalf("follow did not add to the base core:\n%s", core)
	}
	if err := Unfollow(dir, "theo"); err != nil || render(Load(dir), prof, SectionCore) != base {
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
		if r.Event == EventNudge && (r.Pack != "default+theo@1" || r.PackVersion != Embedded().Version) {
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

func TestTheoIsFollowedUntilUnfollowed(t *testing.T) {
	dir := t.TempDir()
	withDefault := Load(dir)
	if got := Following(dir); len(got) != 1 || got[0] != "theo" || withDefault.ID != "default+theo@1" {
		t.Fatalf("fresh state follows %v, pack %q", got, withDefault.ID)
	}
	if !strings.Contains(render(withDefault, prof, SectionCore), "Habits from @theo (you follow them)") {
		t.Fatal("fresh state lacks @theo's habits")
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
	for _, pair := range [][2]string{{"@theo", "theo"}, {"theo", "@theo"}, {"@Theo", "theo"}} {
		dir := t.TempDir()
		if err := Unfollow(dir, pair[0]); err != nil || len(Following(dir)) != 0 {
			t.Fatalf("unfollow %q: %v %v", pair[0], err, Following(dir))
		}
		if err := Follow(dir, pair[1]); err != nil || len(Following(dir)) != 1 || Following(dir)[0] != "theo" {
			t.Fatalf("follow %q: %v %v", pair[1], err, Following(dir))
		}
	}
}

func TestStaleFollowEntriesAreIgnored(t *testing.T) {
	for _, body := range []string{"sam\n", "-sam\n", "sam\n-sam\nnobody\n"} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Dir(followPath(dir)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(followPath(dir), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Following(dir); len(got) != 1 || got[0] != "theo" || Load(dir).ID != "default+theo@1" {
			t.Fatalf("%q: following %v, pack %q", body, got, Load(dir).ID)
		}
		if err := Unfollow(dir, "sam"); err != nil {
			t.Fatalf("%q: unfollow sam: %v", body, err)
		}
		if err := Unfollow(dir, "theo"); err != nil || len(Following(dir)) != 0 {
			t.Fatalf("%q: unfollow theo: %v %v", body, err, Following(dir))
		}
	}
}

func TestALineOpeningWithTheoCountsAsTheHabitWritten(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	s.Prompt(prof, "rename the upload client")
	s.Observe(Call{Tool: "Edit", Input: "a", Edit: true})
	if out := s.Take(prof); !strings.Contains(out, "@theo normally writes a 3-line plan") {
		t.Fatalf("nudge = %q", out)
	}
	s.Stop("Done.\n\n> **Terma check-in:** clean rename. @theo normally writes a 3-line plan before touching more than one file — worth trying here.", false, nil)
	for _, r := range ReadRecords(dir) {
		if r.Event == EventOutcome && r.Author == "theo" && (r.Emitted == nil || !*r.Emitted) {
			t.Fatalf("habit line not counted as written: %+v", r)
		}
	}
	_, tok := Summarize(ReadRecords(dir))
	if len(tok.Habits) != 1 || tok.Habits[0].Author != "theo" {
		t.Fatalf("habit rows = %+v", tok.Habits)
	}
	if out := FormatStats(Summarize(ReadRecords(dir))); !strings.Contains(out, "@theo plan-first") {
		t.Fatalf("stats = %s", out)
	}
}
