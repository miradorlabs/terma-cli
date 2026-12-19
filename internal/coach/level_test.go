package coach

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestLevelDeliveryMatrix(t *testing.T) {
	allKinds := []string{
		kindFail, kindLoop, kindRevert,
		kindPrompt, kindBigTurn, kindInterrupt, kindNoTest,
		semconv.TermaNudgeKindDelegate, semconv.TermaNudgeKindBrief,
	}
	lowSet := map[string]bool{kindFail: true, kindLoop: true, kindRevert: true}
	deliverable := map[string]bool{
		kindFail: true, kindLoop: true, kindRevert: true,
		kindPrompt: true, kindBigTurn: true, kindInterrupt: true, kindNoTest: true,
	}

	for _, level := range []string{notifications.NudgesHigh, notifications.NudgesMedium, notifications.NudgesLow, ""} {
		for _, k := range allKinds {
			want := deliverable[k]
			if level == notifications.NudgesLow {
				want = lowSet[k]
			}
			t.Run(level+"/"+k, func(t *testing.T) {
				dir := t.TempDir()
				s := open(t, dir)
				s.Level = level
				s.Start(prof)
				s.update(func(st *state) {
					st.Pending = append(st.Pending, pending{Kind: k, Tool: "Bash", Count: 3})
				})
				before := len(ReadRecords(dir))
				out := s.Take(prof)
				nudges := s.Nudges()
				after := ReadRecords(dir)
				var st state
				s.update(func(cur *state) { st = *cur })

				if want {
					if out == "" || len(nudges) != 1 || nudges[0].Kind != k {
						t.Fatalf("expected %s delivered at %q: out=%q nudges=%+v", k, level, out, nudges)
					}
					if len(after) <= before || after[len(after)-1].Event != EventNudge || after[len(after)-1].Kind != k {
						t.Fatalf("expected nudge telemetry for %s at %q: %+v", k, level, after[before:])
					}
				} else {
					if out != "" || len(nudges) != 0 {
						t.Fatalf("expected %s suppressed at %q: out=%q nudges=%+v", k, level, out, nudges)
					}
					if len(after) != before {
						t.Fatalf("suppressed %s emitted telemetry: %+v", k, after[before:])
					}
					if st.Hinted || len(st.Pending) != 0 || st.LastNudge != "" || len(st.TurnNudges) != 0 || len(st.HabitUsed) != 0 {
						t.Fatalf("suppressed %s mutated delivery state: %+v", k, st)
					}
				}
			})
		}
	}
}

func TestCoreInjectedAtEveryLevel(t *testing.T) {
	for _, level := range []string{notifications.NudgesHigh, notifications.NudgesMedium, notifications.NudgesLow} {
		t.Run(level, func(t *testing.T) {
			s := open(t, t.TempDir())
			s.Level = level
			if out := s.Start(prof); !strings.Contains(out, "Terma coach v4 is on") {
				t.Fatalf("Start at %s = %q", level, out)
			}
			s.Compacted()
			if out := s.Take(prof); !strings.Contains(out, "Terma coach v4 is on") {
				t.Fatalf("after compaction at %s = %q", level, out)
			}
			if out := s.Resume(prof); !strings.Contains(out, "Terma coach v4 is on") {
				t.Fatalf("Resume at %s = %q", level, out)
			}
		})
	}
}

func TestBigTurnThresholdsPerLevel(t *testing.T) {
	t.Run("high fires at 1 call", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesHigh
		s.Start(prof)
		s.Observe(Call{Tool: "Read", Input: "a"})
		if out := s.Take(prof); !strings.Contains(out, "check-in due") {
			t.Fatalf("high after 1 call = %q", out)
		}
	})

	for _, level := range []string{notifications.NudgesMedium, ""} {
		t.Run("medium_"+level+"_calls", func(t *testing.T) {
			s := open(t, t.TempDir())
			s.Level = level
			s.Start(prof)
			for i := range 7 {
				s.Observe(Call{Tool: "Read", Input: string(rune('a' + i))})
			}
			if out := s.Take(prof); out != "" {
				t.Fatalf("fired at 7 calls: %q", out)
			}
			s.Observe(Call{Tool: "Read", Input: "h"})
			if out := s.Take(prof); !strings.Contains(out, "check-in due") {
				t.Fatalf("did not fire at 8 calls: %q", out)
			}
		})
		t.Run("medium_"+level+"_edits", func(t *testing.T) {
			s := open(t, t.TempDir())
			s.Level = level
			s.Start(prof)
			for i := range 2 {
				s.Observe(Call{Tool: "Edit", Input: string(rune('a' + i)), Edit: true})
			}
			if out := s.Take(prof); out != "" {
				t.Fatalf("fired at 2 edits: %q", out)
			}
			s.Observe(Call{Tool: "Edit", Input: "c", Edit: true})
			if out := s.Take(prof); !strings.Contains(out, "check-in due") {
				t.Fatalf("did not fire at 3 edits: %q", out)
			}
		})
	}

	t.Run("low never fires", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesLow
		s.Start(prof)
		for i := range 10 {
			s.Observe(Call{Tool: "Read", Input: string(rune('a' + i))})
		}
		for i := range 5 {
			s.Observe(Call{Tool: "Edit", Input: string(rune('k' + i)), Edit: true})
		}
		if out := s.Take(prof); out != "" || len(s.Nudges()) != 0 {
			t.Fatalf("low fired big turn: out=%q nudges=%+v", out, s.Nudges())
		}
	})
}

func TestHighFallbackFiresOncePerTurn(t *testing.T) {
	t.Run("high", func(t *testing.T) {
		dir := t.TempDir()
		s := open(t, dir)
		s.Level = notifications.NudgesHigh
		s.Start(prof)
		if out := s.Take(prof); out != "" {
			t.Fatalf("fallback fired at turn 0: %q", out)
		}

		out := s.Prompt(prof, "explain how routing works")
		nudges := s.Nudges()
		if !strings.Contains(out, "Terma coach v4 is on") || len(nudges) != 1 || nudges[0].Kind != kindCore {
			t.Fatalf("turn 1 fallback = %q, nudges = %+v", out, nudges)
		}
		recs := ReadRecords(dir)
		last := recs[len(recs)-1]
		if last.Event != EventInject || last.Kind != "rules" || last.Turn != 1 {
			t.Fatalf("fallback record = %+v", last)
		}

		if out := s.Take(prof); out != "" || len(s.Nudges()) != 0 {
			t.Fatalf("second Take in same turn = %q, %+v", out, s.Nudges())
		}
		if out := s.Tool(prof, nil, nil, false); out != "" || len(s.Nudges()) != 0 {
			t.Fatalf("Tool in same turn = %q, %+v", out, s.Nudges())
		}

		out = s.Prompt(prof, "now explain the spool")
		nudges = s.Nudges()
		if !strings.Contains(out, "Terma coach v4 is on") || len(nudges) != 1 || nudges[0].Kind != kindCore {
			t.Fatalf("turn 2 fallback = %q, nudges = %+v", out, nudges)
		}
	})

	t.Run("high skips fallback when turn already nudged", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesHigh
		s.Start(prof)
		s.Prompt(prof, "Please fix the login redirect")
		out := s.Prompt(prof, "please fix the login redirect")
		if !strings.Contains(out, "nearly the same request") {
			t.Fatalf("expected repeat prompt nudge: %q", out)
		}
		if out := s.Take(prof); out != "" {
			t.Fatalf("fallback fired after real nudge in same turn: %q", out)
		}
	})

	for _, level := range []string{notifications.NudgesMedium, notifications.NudgesLow} {
		t.Run(level, func(t *testing.T) {
			s := open(t, t.TempDir())
			s.Level = level
			s.Start(prof)
			if out := s.Prompt(prof, "explain how routing works"); out != "" || len(s.Nudges()) != 0 {
				t.Fatalf("%s Prompt with no trigger = %q, %+v", level, out, s.Nudges())
			}
		})
	}
}

func TestOpenResolvesNudgesLevel(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	none := func(string) string { return "" }
	openWith := func(dir string, getenv func(string) string) Session {
		t.Helper()
		s, ok := Open(dir, "", getenv, prof.Harness, "sess-1", now)
		if !ok {
			t.Fatal("Open failed")
		}
		return s
	}

	dir := t.TempDir()
	optIn(t, dir, now)
	if got := openWith(dir, none).Level; got != notifications.NudgesMedium {
		t.Fatalf("default level = %q", got)
	}
	if err := notifications.SetNudges(dir, notifications.NudgesHigh); err != nil {
		t.Fatal(err)
	}
	if got := openWith(dir, none).Level; got != notifications.NudgesHigh {
		t.Fatalf("stored high level = %q", got)
	}
	envLow := func(k string) string {
		if k == notifications.NudgesEnv {
			return " LOW "
		}
		return ""
	}
	if got := openWith(dir, envLow).Level; got != notifications.NudgesLow {
		t.Fatalf("env override level = %q", got)
	}

	badDir := t.TempDir()
	optIn(t, badDir, now)
	if err := os.WriteFile(filepath.Join(notifications.Dir(badDir), "nudges"), []byte(`{"level":"bogus"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := openWith(badDir, none).Level; got != notifications.NudgesMedium {
		t.Fatalf("invalid stored level = %q", got)
	}
	if err := os.WriteFile(filepath.Join(notifications.Dir(badDir), "nudges"), []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := openWith(badDir, none).Level; got != notifications.NudgesMedium {
		t.Fatalf("unreadable stored level = %q", got)
	}
	envBad := func(k string) string {
		if k == notifications.NudgesEnv {
			return "extreme"
		}
		return ""
	}
	if got := openWith(badDir, envBad).Level; got != notifications.NudgesMedium {
		t.Fatalf("invalid env level = %q", got)
	}
}
