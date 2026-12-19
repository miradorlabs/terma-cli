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
	muteLineRe      = regexp.MustCompile(`^>[ \t]*(Not useful\? Type .*)$`)
	malformedRe     = regexp.MustCompile(`^>[ \t]*\*\*(?:::[ \t]+)?Terma`)
	placeholderRe   = regexp.MustCompile(`<[^<>\n]{1,80}>`)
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
		"{{mute_hint}}", "Not useful? Type `terma snooze` (until tomorrow) or `terma off`.",
		"{{version}}", "4",
	)
	out := replacer.Replace(s)
	out = contractTemplateTokenRe.ReplaceAllString(out, "sample")
	out = strings.ReplaceAll(out, "<habit>", "Say the goal behind the ask")
	out = contractPlaceholderRe.ReplaceAllString(out, "sample text")
	return out
}

func hasPlaceholder(s string) bool {
	if !strings.ContainsRune(s, '<') {
		return false
	}
	return placeholderRe.MatchString(stripCodeSpans(s))
}

func stripCodeSpans(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '`' {
			b.WriteByte(s[i])
			i++
			continue
		}
		endOpen := i
		for endOpen < len(s) && s[endOpen] == '`' {
			endOpen++
		}
		n := endOpen - i
		if closePos := findClosingBackticks(s, endOpen, n); closePos >= 0 {
			i = closePos + n
			continue
		}
		b.WriteString(s[i:endOpen])
		i = endOpen
	}
	return b.String()
}

func findClosingBackticks(s string, start, n int) int {
	for i := start; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		end := i
		for end < len(s) && s[end] == '`' {
			end++
		}
		if end-i == n {
			return i
		}
		i = end
	}
	return -1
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
		if idx >= 0 {
			fragment = raw[idx:]
		}
		line := strings.TrimRightFunc(substituteGuideTemplate(fragment), unicode.IsSpace)
		switch m := termaLineRe.FindStringSubmatch(line); {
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
	legacySeen, _, _ := checkTermaLines(t, "> **Terma check-in:** legacy format still parses.")
	if !legacySeen["check-in"] {
		t.Error("legacy Terma line not recognised")
	}
}

func TestRenderedNudgeLineContract(t *testing.T) {
	d := testGuide(t).withFollows(t.TempDir())
	for section := range d.sections {
		if suffix, ok := strings.CutPrefix(section, "nudge-"); ok {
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
			habit, ok := d.nudgeHabit(k, nil, "")
			if !ok || habit.Author != "theo" {
				t.Fatal("missing default habit")
			}
			n := pending{Kind: k, Tool: "Bash", Count: 3}
			for _, hint := range []bool{false, true} {
				text := nudgeText(d, Profile{RulesFile: "AGENTS.md"}, n, hint, habitLine(habit), template)
				if !strings.Contains(text, "Followed habit: @theo normally ") || contractTemplateTokenRe.MatchString(text) {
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
