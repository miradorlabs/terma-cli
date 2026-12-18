package coach

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sessionFor(t *testing.T, dir, id string) Session {
	t.Helper()
	optIn(t, dir, time.Unix(1_799_000_000, 0))
	s, ok := Open(dir, "", func(string) string { return "" }, prof.Harness, id, time.Unix(1_800_000_000, 0))
	if !ok {
		t.Fatal("Open refused a valid session")
	}
	return s
}

func TestAPackOverridesTheGuideUntilReset(t *testing.T) {
	dir := t.TempDir()
	dev := t.TempDir()
	if err := os.WriteFile(filepath.Join(dev, "coach.md"), liveDoc("5", "DEVPACK"), 0o600); err != nil {
		t.Fatal(err)
	}
	if d, err := UsePack(dir, dev); err != nil || d.Version != 5 || Load(dir, "").Version != 5 {
		t.Fatalf("dev pack: %v", err)
	}
	if err := ResetPack(dir); err != nil || Load(dir, "").ID != DefaultID {
		t.Fatalf("reset: %v %q", err, Load(dir, "").ID)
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
		if r.Event == EventNudge && (r.Pack != DefaultID || r.PackVersion != Embedded().Version) {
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
