package coach

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/notifications"
)

const timingReport = "testdata/nudge_timing.txt"

var (
	timingLevels = []string{notifications.NudgesGuide, notifications.NudgesBalanced, notifications.NudgesQuiet}
	timingKinds  = []string{kindFail, kindLoop, kindRevert, kindPrompt, kindBigTurn, kindInterrupt, kindNoTest}
	quietWants   = []string{kindFail, kindLoop, kindRevert}
)

type timingSession struct {
	name  string
	turns []timingTurn
}

type timingTurn struct {
	prompt string
	acts   []timingAct
	want   []string
}

type timingAct func(Session)

func toolCall(tool string, input map[string]string, failure, result string, edit bool) timingAct {
	return func(s Session) {
		raw, err := json.Marshal(input)
		if err != nil {
			panic(err)
		}
		c := CallFrom(tool, raw, nil, edit)
		c.Failed, c.Error, c.Result = failure != "", failure, result
		s.Tool(prof, nil, []Call{c}, false)
	}
}

func runs(command string) timingAct {
	return toolCall("Bash", map[string]string{"command": command}, "", "", false)
}

func fails(command, failure string) timingAct {
	return toolCall("Bash", map[string]string{"command": command}, failure, "", false)
}

func reads(path string) timingAct {
	return toolCall("Read", map[string]string{"file_path": path}, "", "", false)
}

func edits(path, content string) timingAct {
	return toolCall("Edit", map[string]string{"file_path": path, "new_string": content}, "", hash(content), true)
}

func interrupted() timingAct { return Session.Interrupted }

func replies(text string) timingAct { return func(s Session) { s.Stop(text, false) } }

type timingTally struct{ hit, falseAlarm, miss int }

func (c timingTally) String() string {
	rate := func(of int) string {
		if of == 0 {
			return "-"
		}
		return fmt.Sprintf("%.2f", float64(c.hit)/float64(of))
	}
	return fmt.Sprintf("%6d %6d %6d %10s %7s", c.hit, c.falseAlarm, c.miss, rate(c.hit+c.falseAlarm), rate(c.hit+c.miss))
}

func (c *timingTally) add(fired, wanted int) {
	hit := min(fired, wanted)
	c.hit, c.falseAlarm, c.miss = c.hit+hit, c.falseAlarm+fired-hit, c.miss+wanted-hit
}

func firedByTurn(t *testing.T, session timingSession, level string) [][]string {
	t.Helper()
	s := open(t, t.TempDir())
	s.Level = level
	s.Start(prof)
	out := make([][]string, len(session.turns))
	for i, turn := range session.turns {
		collect := func() {
			for _, n := range s.Nudges() {
				if n.Kind != kindCore {
					out[i] = append(out[i], n.Kind)
				}
			}
			*s.fired = nil
		}
		s.Prompt(prof, turn.prompt)
		collect()
		for _, act := range turn.acts {
			act(s)
			collect()
		}
	}
	return out
}

func occurrences(kinds []string, kind string) int {
	n := 0
	for _, k := range kinds {
		if k == kind {
			n++
		}
	}
	return n
}

func nudgeTiming(t *testing.T) string {
	t.Helper()
	perKind, perLevel, cells := map[string]*timingTally{}, map[string]*timingTally{}, map[string]*timingTally{}
	tally := func(m map[string]*timingTally, key string, fired, wanted int) {
		if m[key] == nil {
			m[key] = &timingTally{}
		}
		m[key].add(fired, wanted)
	}
	var gaps strings.Builder
	for _, level := range timingLevels {
		for _, session := range timingSessions {
			for i, fired := range firedByTurn(t, session, level) {
				for _, kind := range timingKinds {
					f, w := occurrences(fired, kind), occurrences(session.turns[i].want, kind)
					if level == notifications.NudgesQuiet && !slices.Contains(quietWants, kind) {
						w = 0
					}
					tally(perKind, kind, f, w)
					tally(perLevel, level, f, w)
					tally(cells, level+" "+kind, f, w)
					switch {
					case f > w:
						fmt.Fprintf(&gaps, "%s: false alarm: %s in %q turn %d\n", level, kind, session.name, i+1)
					case f < w:
						fmt.Fprintf(&gaps, "%s: miss: %s in %q turn %d\n", level, kind, session.name, i+1)
					}
				}
			}
		}
	}
	var out strings.Builder
	table := func(title string, keys []string, m map[string]*timingTally) {
		fmt.Fprintf(&out, "%-24s %6s %6s %6s %10s %7s\n", title, "hits", "false", "missed", "precision", "recall")
		for _, k := range keys {
			fmt.Fprintf(&out, "%-24s %s\n", k, m[k])
		}
		out.WriteString("\n")
	}
	var both []string
	for _, level := range timingLevels {
		for _, kind := range timingKinds {
			both = append(both, level+" "+kind)
		}
	}
	table("kind", timingKinds, perKind)
	table("level", timingLevels, perLevel)
	table("level and kind", both, cells)
	out.WriteString(gaps.String())
	return out.String()
}

func TestNudgeTimingMatchesTheRecordedReport(t *testing.T) {
	got := nudgeTiming(t)
	want, err := os.ReadFile(timingReport)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("nudge timing changed. If the change is intended, replace %s with:\n%s", timingReport, got)
	}
}

func TestNudgeTimingLabelsCoverEveryKind(t *testing.T) {
	wanted := map[string]int{}
	silent := 0
	for _, session := range timingSessions {
		quiet := true
		for _, turn := range session.turns {
			for _, kind := range turn.want {
				if !slices.Contains(timingKinds, kind) {
					t.Errorf("%s wants an unknown nudge %q", session.name, kind)
				}
				wanted[kind]++
				quiet = false
			}
		}
		if quiet {
			silent++
		}
	}
	for kind := range kinds {
		if wanted[kind] == 0 {
			t.Errorf("no session wants a %s nudge", kind)
		}
	}
	if silent*3 < len(timingSessions) {
		t.Errorf("only %d of %d sessions want silence", silent, len(timingSessions))
	}
}
