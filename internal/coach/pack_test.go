package coach

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFollowAddsHabitsAndUnfollowRestoresTheBase(t *testing.T) {
	dir := t.TempDir()
	base := render(Load(dir), prof, SectionCore)
	if err := Follow(dir, "@Sam"); err != nil {
		t.Fatal(err)
	}
	if err := Follow(dir, "nobody"); err == nil {
		t.Fatal("followed an unknown handle")
	}
	d := Load(dir)
	if d.ID != "default+sam@1" || len(Following(dir)) != 1 {
		t.Fatalf("pack = %q, following %v", d.ID, Following(dir))
	}
	if core := render(d, prof, SectionCore); !strings.HasPrefix(core, base) || !strings.Contains(core, "Habits from @sam (you follow them)") {
		t.Fatalf("follow did not add to the base core:\n%s", core)
	}
	if err := Unfollow(dir, "sam"); err != nil || render(Load(dir), prof, SectionCore) != base {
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
	if err := Follow(dir, "sam"); err != nil {
		t.Fatal(err)
	}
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
		if r.Event == EventNudge && (r.Pack != "default+sam@1" || r.PackVersion != Embedded().Version) {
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
