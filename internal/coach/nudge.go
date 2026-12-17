package coach

import (
	"fmt"
	"strings"
)

const (
	kindFail    = "fail"
	kindLoop    = "loop"
	kindPrompt  = "prompt"
	kindBigTurn = "bigturn"
	kindOff     = "off"
	kindCorrect = "correction"
)

type kind struct {
	sections []string
	nudge    func(pending) string
}

var kinds = map[string]kind{
	kindFail: {[]string{SectionToolFailures}, func(n pending) string {
		return fmt.Sprintf("Terma coach: `%s` has failed %d times this session for what looks like the same reason. Name the cause before trying again, and consider the Fix repeated tool failures habit.", n.Tool, n.Count)
	}},
	kindLoop: {[]string{SectionLoops}, func(n pending) string {
		return fmt.Sprintf("Terma coach: the same `%s` call has run %d times in a row. Say what you learned and change approach before running it again.", n.Tool, n.Count)
	}},
	kindPrompt: {[]string{SectionLoops}, func(pending) string {
		return "Terma coach: the person sent nearly the same request again this session; the last answer may have missed what they wanted."
	}},
	kindBigTurn: {[]string{SectionCheckIns, SectionPromptHabits}, func(n pending) string {
		return fmt.Sprintf("Terma coach: a big task is under way or just finished (%d tool calls in one turn). If you have not checked in for it yet, end with a Terma check-in once it is finished and checked.", n.Count)
	}},
	kindOff: {[]string{SectionOffSwitch}, func(pending) string { return "" }},
	kindCorrect: {[]string{SectionPromptHabits}, func(pending) string {
		return "Terma coach: the last prompt looks like a correction: if it shows something the person knew but left out of an earlier prompt, add one Terma tip with better wording."
	}},
}

var correctionPhrases = []string{
	"as i said", "like i said", "as i mentioned", "i already said", "i already tried", "i already told you", "i told you",
	"no, the other", "no the other", "no, not that", "not that file", "wrong file", "that's not what i asked", "that is not what i asked",
}

func correction(norm string) bool {
	for _, p := range correctionPhrases {
		if strings.Contains(norm, p) {
			return true
		}
	}
	return false
}

var offPhrases = []string{"stop coaching", "coach off", "no tips", "no more tips", "stop the tips", "turn off the coach", "disable the coach"}

func offPhrase(norm string) bool {
	for _, p := range offPhrases {
		if strings.Contains(norm, p) {
			return true
		}
	}
	return false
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
