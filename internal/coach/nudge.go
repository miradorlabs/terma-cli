package coach

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	kindFail      = semconv.TermaNudgeKindFail
	kindLoop      = semconv.TermaNudgeKindLoop
	kindPrompt    = semconv.TermaNudgeKindPrompt
	kindBigTurn   = semconv.TermaNudgeKindBigturn
	kindRevert    = semconv.TermaNudgeKindRevert
	kindInterrupt = semconv.TermaNudgeKindInterrupt
	kindSelf      = "self"
	kindNoTest    = semconv.TermaNudgeKindStopNoTest
	kindCore      = semconv.TermaNudgeKindCore
)

const (
	MuteHint         = notifications.MuteHint
	LinePrefix       = "> **:: Terma"
	legacyLinePrefix = "> **Terma"
	maxHabitIDBytes  = 120
)

type kind struct {
	sections []string
	line     bool
}

var kinds = map[string]kind{
	kindFail:      {[]string{SectionToolFailures}, true},
	kindLoop:      {[]string{SectionLoops}, true},
	kindPrompt:    {[]string{SectionLoops}, false},
	kindBigTurn:   {[]string{SectionCheckIns, SectionPromptHabits}, true},
	kindRevert:    {[]string{SectionLoops}, true},
	kindInterrupt: {[]string{SectionPromptHabits}, false},
	kindNoTest:    {nil, false},
}

func nudgeSection(k string) string { return "nudge-" + strings.ReplaceAll(k, "_", "-") }

type Nudge struct {
	Kind         string
	Tool         string
	Count        int
	Text         string
	HabitID      string
	GuideID      string
	GuideVersion int
	GuideSource  string
	habit        string
}

func (n Nudge) Deliverable() bool {
	_, ok := kinds[n.Kind]
	return n.Kind == kindCore || ok
}

func (s Session) Nudges() []Nudge {
	if s.fired == nil {
		return nil
	}
	return slices.Clone(*s.fired)
}

func (s Session) recordDelivery(d Doc, n pending, text, habit, habitID string) {
	if len(habitID) > maxHabitIDBytes {
		cut := maxHabitIDBytes
		for cut > 0 && !utf8.RuneStart(habitID[cut]) {
			cut--
		}
		habitID = habitID[:cut]
	}
	if s.fired != nil {
		*s.fired = append(*s.fired, Nudge{
			Kind: n.Kind, Tool: n.Tool, Count: n.Count, Text: text, HabitID: habitID, habit: habit,
			GuideID: d.ID, GuideVersion: d.Version, GuideSource: d.Source,
		})
	}
}

func nudgeText(d Doc, p Profile, n pending, hint bool, habit, level string) string {
	sec := nudgeSection(n.Kind)
	text := d.sectionFor(sec, level)
	if text == "" {
		text = Embedded().sectionFor(sec, level)
	}
	h := ""
	if hint {
		h = "\n> " + MuteHint
	}
	text = strings.NewReplacer("{{tool}}", n.Tool, "{{count}}", strconv.Itoa(n.Count), "{{hint}}", h).Replace(text)
	return fill(d, p, text+habit)
}

func CommandShape(command string) string {
	fields := strings.Fields(command)
	var keep []string
	for _, f := range fields {
		if strings.Contains(f, "=") && len(keep) == 0 {
			continue
		}
		if f == "&&" || f == "||" || f == "|" || f == ";" {
			break
		}
		keep = append(keep, f)
		if len(keep) == 2 {
			break
		}
	}
	return strings.Join(keep, " ")
}

func Join(parts ...string) string {
	var keep []string
	for _, p := range parts {
		if p != "" {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, "\n\n")
}

const NoticeWindow = 5 * time.Minute

var noticePhrases = map[string]string{
	kindFail:      "repeated tool failures — asked the agent to change approach",
	kindLoop:      "repeated call — asked the agent to step back",
	kindPrompt:    "repeated prompt — tip sent to the agent",
	kindBigTurn:   "big turn — asked the agent for a check-in",
	kindRevert:    "edit reverted — asked the agent to rethink",
	kindInterrupt: "interruption noted — prompt tip sent to the agent",
	kindNoTest:    "code changed without a test run — reminded the agent",
}

func (s Session) Notice() string {
	if s.fired == nil {
		return ""
	}
	for _, f := range *s.fired {
		if p, ok := noticePhrases[f.Kind]; ok {
			if f.habit != "" {
				p += " (habit: " + f.habit + ")"
			}
			return "Terma coach: " + p
		}
	}
	return ""
}

func RecentNudge(stateDir, harness, id string, now time.Time) string {
	if stateDir == "" || !harnessName.MatchString(harness) || !session.ValidID(id) {
		return ""
	}
	data, err := os.ReadFile(Session{StateDir: stateDir, Harness: harness, ID: id}.path())
	if err != nil {
		return ""
	}
	var st state
	if json.Unmarshal(data, &st) != nil || st.LastNudge == "" {
		return ""
	}
	if age := now.Sub(st.NudgedAt); age < 0 || age > NoticeWindow {
		return ""
	}
	return "coach: " + strings.ReplaceAll(st.LastNudge, "_", " ") + " nudge"
}
