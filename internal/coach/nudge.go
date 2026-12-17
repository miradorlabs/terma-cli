package coach

import (
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/notifications"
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

var habitKinds = map[string]bool{
	kindFail: true, kindLoop: true, kindBigTurn: true, kindRevert: true, kindInterrupt: true, kindNoTest: true,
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
	if len(d.follows) > 0 && habitKinds[n.Kind] {
		text += habitClause
	}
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
