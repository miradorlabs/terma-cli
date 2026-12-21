package coach

import (
	"os"
	"path/filepath"
	"strconv"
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
	quietSet := map[string]bool{kindFail: true, kindLoop: true, kindRevert: true}
	deliverable := map[string]bool{
		kindFail: true, kindLoop: true, kindRevert: true,
		kindPrompt: true, kindBigTurn: true, kindInterrupt: true, kindNoTest: true,
	}

	for _, level := range []string{notifications.NudgesGuide, notifications.NudgesBalanced, notifications.NudgesQuiet, ""} {
		for _, k := range allKinds {
			want := deliverable[k]
			if level == notifications.NudgesQuiet {
				want = quietSet[k]
			}
			t.Run(level+"/"+k, func(t *testing.T) {
				dir := t.TempDir()
				s := open(t, dir)
				s.Level = level
				s.Start(prof)
				s.update(func(st *state) {
					st.Pending = append(st.Pending, pending{Kind: k, Tool: "Bash", Count: 3})
				})
				out := s.Take(prof)
				nudges := s.Nudges()
				var st state
				s.update(func(cur *state) { st = *cur })

				if want {
					if out == "" || len(nudges) != 1 || nudges[0].Kind != k {
						t.Fatalf("expected %s delivered at %q: out=%q nudges=%+v", k, level, out, nudges)
					}
				} else {
					if out != "" || len(nudges) != 0 {
						t.Fatalf("expected %s suppressed at %q: out=%q nudges=%+v", k, level, out, nudges)
					}
					if st.Hinted || len(st.Pending) != 0 || st.LastNudge != "" || len(st.Sections) != 0 {
						t.Fatalf("suppressed %s mutated delivery state: %+v", k, st)
					}
				}
			})
		}
	}

	t.Run("quiet suppressed repeat prompt leaves loops section for loop nudge", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesQuiet
		s.Start(prof)
		s.Prompt(prof, "please fix the login redirect")
		if out := s.Prompt(prof, "please fix the login redirect"); out != "" || len(s.Nudges()) != 0 {
			t.Fatalf("quiet repeat prompt = %q, %+v", out, s.Nudges())
		}
		c := Call{Tool: "Edit", Input: "same edit"}
		s.Observe(c, c, c)
		want := render(testGuide(t), prof, SectionLoops, notifications.NudgesQuiet)
		if out := s.Take(prof); !strings.Contains(out, want) {
			t.Fatalf("loop nudge lacked loops section: %q", out)
		}
	})
}

func TestQuietSuppressionDoesNotConsumeMarkers(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_800_000_000, 0)
	installGuide(t, dir)
	optIn(t, dir, now)
	if err := notifications.SetNudges(dir, notifications.NudgesQuiet); err != nil {
		t.Fatal(err)
	}
	none := func(string) string { return "" }
	reopen := func() Session {
		t.Helper()
		s, ok := Open(dir, "", none, prof.Harness, "sess-1", now)
		if !ok {
			t.Fatal("Open failed")
		}
		return s
	}

	s := reopen()
	s.Start(prof)
	if out := s.Prompt(prof, "please fix the login redirect"); out != "" {
		t.Fatalf("quiet prompt 1 = %q", out)
	}
	if out := s.Prompt(prof, "please fix the login redirect"); out != "" || len(s.Nudges()) != 0 {
		t.Fatalf("quiet repeat prompt = %q, %+v", out, s.Nudges())
	}
	s.Interrupted()
	if out := s.Take(prof); out != "" || len(s.Nudges()) != 0 {
		t.Fatalf("quiet interrupt = %q, %+v", out, s.Nudges())
	}
	s.Observe(Call{Tool: "Edit", Shape: "main.go", Input: "edit 1", Edit: true})
	s.Stop("Done.", false)
	if out := s.Take(prof); out != "" || len(s.Nudges()) != 0 {
		t.Fatalf("quiet untested stop = %q, %+v", out, s.Nudges())
	}
	s.update(func(st *state) {
		s.trigger(st, pending{Kind: kindInterrupt, Pattern: "x"})
		if len(st.Nudged) != 0 || len(st.KindAt) != 0 || len(st.Pending) != 0 {
			t.Fatalf("quiet consumed markers: nudged=%+v kindAt=%+v pending=%+v", st.Nudged, st.KindAt, st.Pending)
		}
	})

	if err := notifications.SetNudges(dir, notifications.NudgesBalanced); err != nil {
		t.Fatal(err)
	}
	s = reopen()
	if out := s.Prompt(prof, "please fix the login redirect"); !strings.Contains(out, "nearly the same request") {
		t.Fatalf("balanced repeat prompt = %q", out)
	}
	s.Interrupted()
	if out := s.Take(prof); !strings.Contains(out, "stopped your last turn") {
		t.Fatalf("balanced interrupt = %q", out)
	}
	s.Observe(Call{Tool: "Edit", Shape: "main.go", Input: "edit 2", Edit: true})
	s.Stop("Done.", false)
	if out := s.Take(prof); !strings.Contains(out, "ended without running a test") {
		t.Fatalf("balanced untested stop = %q", out)
	}
}

func TestCoreInjectedAtEveryLevel(t *testing.T) {
	for _, level := range []string{notifications.NudgesGuide, notifications.NudgesBalanced, notifications.NudgesQuiet} {
		t.Run(level, func(t *testing.T) {
			s := open(t, t.TempDir())
			s.Level = level
			if out := s.Start(prof); !strings.Contains(out, "Terma coach v8 is on") {
				t.Fatalf("Start at %s = %q", level, out)
			}
			s.Compacted()
			if out := s.Take(prof); !strings.Contains(out, "Terma coach v8 is on") {
				t.Fatalf("after compaction at %s = %q", level, out)
			}
			if out := s.Resume(prof); !strings.Contains(out, "Terma coach v8 is on") {
				t.Fatalf("Resume at %s = %q", level, out)
			}
		})
	}
}

func TestBigTurnThresholdsPerLevel(t *testing.T) {
	t.Run("guide fires at 1 call", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesGuide
		s.Start(prof)
		s.Observe(Call{Tool: "Read", Input: "a"})
		if out := s.Take(prof); !strings.Contains(out, "check-in due") {
			t.Fatalf("guide after 1 call = %q", out)
		}
	})

	for _, level := range []string{notifications.NudgesBalanced} {
		t.Run("balanced_"+level+"_calls", func(t *testing.T) {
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
		t.Run("balanced_"+level+"_edits", func(t *testing.T) {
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

	t.Run("quiet never fires", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesQuiet
		s.Start(prof)
		for i := range 10 {
			s.Observe(Call{Tool: "Read", Input: string(rune('a' + i))})
		}
		for i := range 5 {
			s.Observe(Call{Tool: "Edit", Input: string(rune('k' + i)), Edit: true})
		}
		if out := s.Take(prof); out != "" || len(s.Nudges()) != 0 {
			t.Fatalf("quiet fired big turn: out=%q nudges=%+v", out, s.Nudges())
		}
	})
}

func TestGuideFallbackFiresOncePerTurn(t *testing.T) {
	t.Run("guide", func(t *testing.T) {
		dir := t.TempDir()
		s := open(t, dir)
		s.Level = notifications.NudgesGuide
		s.Start(prof)
		if out := s.Take(prof); out != "" {
			t.Fatalf("fallback fired at turn 0: %q", out)
		}

		refresh := render(testGuide(t), prof, SectionRefresh, s.Level)
		if refresh == "" {
			t.Fatal("the guide has no refresh section")
		}
		out := s.Prompt(prof, "explain how routing works")
		nudges := s.Nudges()
		if out != refresh || len(nudges) != 1 || nudges[0].Kind != kindCore {
			t.Fatalf("turn 1 fallback = %q, nudges = %+v", out, nudges)
		}

		if out := s.Take(prof); out != "" || len(s.Nudges()) != 0 {
			t.Fatalf("second Take in same turn = %q, %+v", out, s.Nudges())
		}
		if out := s.Tool(prof, nil, nil, false); out != "" || len(s.Nudges()) != 0 {
			t.Fatalf("Tool in same turn = %q, %+v", out, s.Nudges())
		}

		out = s.Prompt(prof, "now explain the spool")
		nudges = s.Nudges()
		if out != refresh || len(nudges) != 1 || nudges[0].Kind != kindCore {
			t.Fatalf("turn 2 fallback = %q, nudges = %+v", out, nudges)
		}
	})

	t.Run("guide skips fallback when turn already nudged", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesGuide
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

	for _, level := range []string{notifications.NudgesBalanced, notifications.NudgesQuiet} {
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
	if err := os.Remove(filepath.Join(notifications.Dir(dir), "nudges")); err != nil {
		t.Fatal(err)
	}
	if got := openWith(dir, none).Level; got != notifications.NudgesGuide {
		t.Fatalf("default level = %q", got)
	}
	if err := notifications.SetNudges(dir, notifications.NudgesQuiet); err != nil {
		t.Fatal(err)
	}
	if got := openWith(dir, none).Level; got != notifications.NudgesQuiet {
		t.Fatalf("stored quiet level = %q", got)
	}

	badDir := t.TempDir()
	optIn(t, badDir, now)
	if err := os.WriteFile(filepath.Join(notifications.Dir(badDir), "nudges"), []byte(`{"level":"bogus"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := openWith(badDir, none).Level; got != notifications.NudgesGuide {
		t.Fatalf("invalid stored level = %q", got)
	}
	if err := os.WriteFile(filepath.Join(notifications.Dir(badDir), "nudges"), []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := openWith(badDir, none).Level; got != notifications.NudgesGuide {
		t.Fatalf("unreadable stored level = %q", got)
	}
}

func withoutVariants(guide []byte) string {
	var kept []string
	skip := false
	for line := range strings.SplitSeq(string(guide), "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "<!-- section: "); ok {
			skip = strings.Contains(name, "@")
		}
		if !skip {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func TestPerLevelSectionVariants(t *testing.T) {
	variantDoc := withoutVariants(guideData(t)) + strings.Join([]string{
		"",
		"<!-- section: core@quiet -->",
		"QUIET CORE v{{version}} for {{rules_file}}.",
		"<!-- section: nudge-fail@guide -->",
		"GUIDE FAIL for {{tool}} ({{count}}).{{hint}}",
		"<!-- section: tool-failures@guide -->",
		"GUIDE TOOL FAILURES section.",
		"<!-- section: core@LOUD -->",
		"UPPER LEAK MUST BE DROPPED",
		"<!-- section: future2@quiet -->",
		"DIGIT LEAK MUST BE DROPPED",
		"<!-- section: nudge-fail@loud -->",
		"LOUD LEAK MUST BE DROPPED",
		"<!-- section: mystery@guide -->",
		"MYSTERY LEAK MUST BE DROPPED",
	}, "\n")

	d, err := Parse([]byte(variantDoc))
	if err != nil {
		t.Fatalf("Parse variant doc: %v", err)
	}
	if d.Section("nudge-fail@loud") != "" || d.Section("mystery@guide") != "" {
		t.Fatalf("invalid variants were stored: loud=%q mystery=%q", d.Section("nudge-fail@loud"), d.Section("mystery@guide"))
	}
	if tf := d.Section("tool-failures@guide"); strings.Contains(tf, "LEAK") {
		t.Fatalf("ignored variant leaked into preceding section: %q", d.Section("tool-failures@guide"))
	}

	useVariantGuide := func(t *testing.T, s Session) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "coach.md")
		if err := os.WriteFile(path, []byte(variantDoc), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := UseGuide(s.StateDir, path); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("guide delivers nudge-fail@guide and tool-failures@guide", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesGuide
		useVariantGuide(t, s)
		s.Start(prof)
		fail := Call{Tool: "Bash", Shape: "go test", Input: "x", Failed: true}
		s.Observe(fail, fail, fail)
		out := s.Take(prof)
		if !strings.Contains(out, "GUIDE FAIL for Bash (3).") || !strings.Contains(out, "GUIDE TOOL FAILURES section.") {
			t.Fatalf("guide fail = %q", out)
		}
	})

	for _, level := range []string{notifications.NudgesBalanced, notifications.NudgesQuiet} {
		t.Run(level+" falls back to base nudge-fail", func(t *testing.T) {
			s := open(t, t.TempDir())
			s.Level = level
			useVariantGuide(t, s)
			s.Start(prof)
			fail := Call{Tool: "Bash", Shape: "go test", Input: "x", Failed: true}
			s.Observe(fail, fail, fail)
			out := s.Take(prof)
			if !strings.Contains(out, "Terma coach: `Bash` has failed 3 times") || strings.Contains(out, "GUIDE FAIL") {
				t.Fatalf("%s fail = %q", level, out)
			}
		})
	}

	t.Run("quiet uses core@quiet on SessionStart", func(t *testing.T) {
		s := open(t, t.TempDir())
		s.Level = notifications.NudgesQuiet
		useVariantGuide(t, s)
		out := s.Start(prof)
		if !strings.Contains(out, "QUIET CORE v8 for RULES.md.") || strings.Contains(out, "Terma coach v8 is on") {
			t.Fatalf("quiet start = %q", out)
		}
	})

	t.Run("a level change re-sends core in the new variant", func(t *testing.T) {
		s := open(t, t.TempDir())
		useVariantGuide(t, s)
		s.Start(prof)
		s.Level = notifications.NudgesQuiet
		if out := s.Take(prof); !strings.HasPrefix(out, "QUIET CORE v8") {
			t.Fatalf("after switching to quiet = %q", out)
		}
		if out := s.Take(prof); out != "" {
			t.Fatalf("re-sent core twice = %q", out)
		}
	})

	t.Run("core@guide over CoreLimit is rejected", func(t *testing.T) {
		oversized := string(guideData(t)) + "\n<!-- section: core@guide -->\n" + strings.Repeat("x", CoreLimit+1) + "\n"
		if _, err := Parse([]byte(oversized)); err == nil || !strings.Contains(err.Error(), "core@guide") {
			t.Fatalf("Parse oversized core@guide = %v, want size cap error", err)
		}
	})
}

func TestQuietTurnsResendCoreOnlyEveryTenth(t *testing.T) {
	s := open(t, t.TempDir())
	s.Level = notifications.NudgesGuide
	s.Start(prof)
	core := s.renderCore(testGuide(t), prof)
	refresh := render(testGuide(t), prof, SectionRefresh, s.Level)
	for turn := 1; turn <= 3*CoreEvery; turn++ {
		want := refresh
		if turn%CoreEvery == 0 {
			want = core
		}
		if out := s.Prompt(prof, "question "+strconv.Itoa(turn)); out != want {
			t.Fatalf("turn %d = %q, want %q", turn, out, want)
		}
	}
	s.Compacted()
	if out := s.Prompt(prof, "after the compaction"); out != core {
		t.Fatalf("after compaction = %q, want the core guide", out)
	}
	if out := s.Prompt(prof, "and the next one"); out != refresh {
		t.Fatalf("turn after the resend = %q, want the refresh line", out)
	}
}

func TestGuideWithoutRefreshStaysSilentOnQuietTurns(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Level = notifications.NudgesGuide
	src := filepath.Join(t.TempDir(), "coach.md")
	head, rest, _ := strings.Cut(string(guideData(t)), "<!-- section: refresh -->")
	_, tail, _ := strings.Cut(rest, "<!-- section: ")
	if err := os.WriteFile(src, []byte(head+"<!-- section: "+tail), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UseGuide(dir, src); err != nil {
		t.Fatal(err)
	}
	s.Start(prof)
	if out := s.Prompt(prof, "explain how routing works"); out != "" || len(s.Nudges()) != 0 {
		t.Fatalf("quiet turn = %q, %+v", out, s.Nudges())
	}
}
