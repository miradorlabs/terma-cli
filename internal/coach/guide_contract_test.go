package coach

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
)

var (
	newlineReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n")
	termaLineRe     = regexp.MustCompile(`^>[ \t]*\*\*(?:::[ \t]+)?Terma (check-in|suggestion|tip)(?:[ \t]*` + "\u00b7" + `[ \t]*(?P<habit>[^:*\n]{1,60}))?:\*\*[ \t]*(?P<text>\S.*)$`)
	muteLineRe      = regexp.MustCompile("^>[ \t]*(Type `terma coach` for coach options\\.)$")
	malformedRe     = regexp.MustCompile("^>[ \t]*(?:\\*\\*(?:::[ \t]+)?|`(?:::[ \t]*)?)Terma")
)

var (
	contractTemplateTokenRe = regexp.MustCompile(`\{\{[^}]+\}\}`)
	contractPlaceholderRe   = regexp.MustCompile(`<[^<>\n]+>`)
)

func substituteGuideTemplate(s string) string {
	replacer := strings.NewReplacer(
		"{{rules_file}}", "AGENTS.md",
		"{{hint}}", "",
		"{{tool}}", "Bash",
		"{{count}}", "3",
		"{{mute_hint}}", "Type `terma coach` for coach options.",
		"{{version}}", "4",
	)
	out := replacer.Replace(s)
	out = contractTemplateTokenRe.ReplaceAllString(out, "sample")
	out = strings.ReplaceAll(out, "<habit>", "Say the goal behind the ask")
	out = contractPlaceholderRe.ReplaceAllString(out, "sample text")
	return out
}

func checkTermaLines(t *testing.T, text string) (kinds, habits map[string]bool, mutes int) {
	t.Helper()
	kinds, habits = map[string]bool{}, map[string]bool{}
	for i, raw := range strings.Split(newlineReplacer.Replace(text), "\n") {
		fragment := raw
		idx := strings.Index(raw, "> **:: Terma ")
		if idx < 0 {
			idx = strings.Index(raw, "> **Terma ")
		}
		if idx < 0 {
			idx = strings.Index(raw, "> `:: Terma ")
		}
		if idx >= 0 {
			fragment = raw[idx:]
		}
		line := strings.TrimRightFunc(substituteGuideTemplate(fragment), unicode.IsSpace)
		m := termaLineRe.FindStringSubmatch(line)
		if m == nil {
			m = codeLabelLineRe.FindStringSubmatch(line)
		}
		switch {
		case m != nil:
			habit := strings.TrimSpace(m[2])
			if hasPlaceholder(habit) || hasPlaceholder(strings.TrimSpace(m[3])) {
				t.Errorf("line %d still has a placeholder: %q", i+1, line)
			}
			kinds[m[1]] = true
			if m[1] == "suggestion" && habit != "" && !strings.Contains(fragment, "<habit>") {
				habits[habit] = true
			}
		case muteLineRe.MatchString(line):
			mutes++
		case idx >= 0 || malformedRe.MatchString(line):
			t.Errorf("malformed Terma line %d: %q", i+1, line)
		}
	}
	return kinds, habits, mutes
}

func TestGuideLineContract(t *testing.T) {
	seen, habits, _ := checkTermaLines(t, string(guideData(t)))
	for _, kind := range []string{"check-in", "suggestion", "tip"} {
		if !seen[kind] {
			t.Errorf("missing %q template", kind)
		}
	}
	for _, habit := range []string{"Fix repeated tool failures", "Change approach", "Restart after two failed corrections"} {
		if !habits[habit] {
			t.Errorf("missing suggestion habit %q", habit)
		}
	}
	for _, legacy := range []string{"> **Terma check-in:** legacy format still parses.", "> **:: Terma check-in:** v7 format still parses."} {
		if seen, _, _ := checkTermaLines(t, legacy); !seen["check-in"] {
			t.Errorf("legacy Terma line not recognised: %q", legacy)
		}
	}
}

func TestRenderedNudgeLineContract(t *testing.T) {
	d := testGuide(t)
	for section := range d.sections {
		base, _, _ := strings.Cut(section, "@")
		if suffix, ok := strings.CutPrefix(base, "nudge-"); ok {
			if _, known := kinds[strings.ReplaceAll(suffix, "-", "_")]; !known {
				t.Errorf("unmapped nudge section %q", section)
			}
		}
	}
	for k, spec := range kinds {
		t.Run(k, func(t *testing.T) {
			template := d.Section(nudgeSection(k))
			if template == "" {
				t.Fatal("missing template")
			}
			n := pending{Kind: k, Tool: "Bash", Count: 3}
			for _, hint := range []bool{false, true} {
				text := nudgeText(d, Profile{RulesFile: "AGENTS.md"}, n, hint, template)
				if contractTemplateTokenRe.MatchString(text) {
					t.Errorf("incomplete rendering: %q", text)
				}
				lines, _, mutes := checkTermaLines(t, text)
				if (spec.line || k == kindNoTest) && len(lines) != 1 {
					t.Errorf("expected a Terma line: %q", text)
				}
				want := 0
				if hint && spec.line {
					want = 1
				}
				if mutes != want {
					t.Errorf("got %d mute lines, want %d in %q", mutes, want, text)
				}
			}
		})
	}
}
