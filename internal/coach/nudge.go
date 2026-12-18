package coach

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	kindFail      = "fail"
	kindLoop      = "loop"
	kindPrompt    = "prompt"
	kindBigTurn   = "bigturn"
	kindRevert    = "revert"
	kindInterrupt = "interrupt"
	kindSelf      = "self"
	kindNoTest    = "stop_no_test"
)

const (
	MuteHint   = notifications.MuteHint
	LinePrefix = "> **Terma"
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

func nudgeText(d Doc, p Profile, n pending, hint bool) string {
	text := d.Section(nudgeSection(n.Kind))
	if text == "" {
		text = Embedded().Section(nudgeSection(n.Kind))
	}
	h := ""
	if hint {
		h = "\n> " + MuteHint
	}
	text = strings.NewReplacer("{{tool}}", n.Tool, "{{count}}", strconv.Itoa(n.Count), "{{hint}}", h).Replace(text)
	return fill(d, p, text)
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

// NoticeWindow is how long the status line keeps showing the last nudge.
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

// Notice is a one-line, content-free message for the person naming the
// first nudge this delivery carried, or "" when none fired.
func (s Session) Notice() string {
	if s.fired == nil {
		return ""
	}
	for _, k := range *s.fired {
		if p, ok := noticePhrases[k]; ok {
			return "Terma coach: " + p
		}
	}
	return ""
}

// RecentNudge returns "coach: <kind> nudge" when the session's last nudge
// fired within NoticeWindow of now. It only reads the session file.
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
