package coach

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
)

var (
	muteLineRe       = regexp.MustCompile("^>[ \t]*(Type `terma coach` for coach options\\.)$")
	termaCandidateRe = regexp.MustCompile(">[ \t]*[*_`]*[ \t]*(?:::[ \t]*)?Terma ")
)

var (
	contractTemplateTokenRe = regexp.MustCompile(`\{\{[^}]+\}\}`)
	contractPlaceholderRe   = regexp.MustCompile(`<[^<>\n]+>`)
)

func substituteGuideTemplate(s string) string {
	replacer := strings.NewReplacer(
		"{{rules_file}}", "AGENTS.md",
		"{{mute_hint}}", "Type `terma coach` for coach options.",
		"{{version}}", "4",
	)
	out := replacer.Replace(s)
	out = contractTemplateTokenRe.ReplaceAllString(out, "sample")
	out = strings.ReplaceAll(out, "<topic>", "Say the goal behind the ask")
	out = contractPlaceholderRe.ReplaceAllString(out, "sample text")
	return out
}

func checkTermaLines(t *testing.T, text string) (kinds, habits map[string]bool, mutes int) {
	t.Helper()
	kinds, habits = map[string]bool{}, map[string]bool{}
	for i, raw := range strings.Split(newlineReplacer.Replace(text), "\n") {
		fragment, idx := raw, -1
		if loc := termaCandidateRe.FindStringIndex(raw); loc != nil {
			idx, fragment = loc[0], raw[loc[0]:]
		}
		line := strings.TrimRightFunc(substituteGuideTemplate(fragment), unicode.IsSpace)
		l, ok := parseTermaLine(line)
		switch {
		case ok:
			kinds[l.Kind] = true
			if l.Kind == "suggestion" && l.Habit != "" && !strings.Contains(fragment, "<topic>") {
				habits[l.Habit] = true
			}
		case muteLineRe.MatchString(line):
			mutes++
		case idx >= 0:
			t.Errorf("malformed Terma line %d: %q", i+1, line)
		}
	}
	return kinds, habits, mutes
}

func TestGuideLineContract(t *testing.T) {
	seen, _, _ := checkTermaLines(t, string(guideData(t)))
	for _, kind := range []string{"suggestion", "tip"} {
		if !seen[kind] {
			t.Errorf("missing %q template", kind)
		}
	}
	for _, legacy := range []string{"> **Terma check-in:** legacy format still parses.", "> **:: Terma check-in:** v7 format still parses.", "> :: Terma check-in: plain label parses.", "> _:: Terma check-in_ italic label parses."} {
		if seen, _, _ := checkTermaLines(t, legacy); !seen["check-in"] {
			t.Errorf("legacy Terma line not recognised: %q", legacy)
		}
	}
}
