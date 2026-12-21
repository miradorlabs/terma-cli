package coach

import (
	"regexp"
	"strings"
	"unicode"
)

const labelStyle = ":*_` \t"

var (
	newlineReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n")
	termaLineRe     = regexp.MustCompile("^>[ \t]*(?P<open>[*_`]*)[ \t]*(?P<mark>::)?[ \t]*Terma (check-in|suggestion|tip)(?:[ \t]*\u00b7[ \t]*(?P<habit>[^:*_`\n]{1,60}))?[ \t]*(?:[:*_`]+[ \t]*|[ \t])(?P<text>[^\\s\u00b7].*)$")
	placeholderRe   = regexp.MustCompile(`<[^<>\n]{1,80}>`)
)

type termaLine struct {
	Kind, Habit, Text string
}

func (s Session) Stop(reply string, active bool) {
	s.update(func(st *state) {
		if st.TurnCode > 0 && !st.TurnTested && !active && levelFor(s.Level).allows(kindNoTest) && st.nudgeOnce(kindNoTest) {
			st.queue(pending{Kind: kindNoTest}, maxPending)
		}
		lines := TermaLines(reply)
		if reply == "" && st.Replied {
			lines = st.ReplyLines
		}
		st.Replied, st.ReplyLines = false, ""
		if lines != "" {
			st.Hinted = true
		}
	})
}

func (s Session) Replied(reply string) {
	lines := TermaLines(reply)
	s.update(func(st *state) {
		st.Replied = true
		if lines != "" {
			st.ReplyLines = strings.TrimSpace(st.ReplyLines + "\n" + lines)
		}
	})
}

func HasLine(reply string) bool { return TermaLines(reply) != "" }

func parseTermaLine(raw string) (termaLine, bool) {
	m := termaLineRe.FindStringSubmatch(strings.TrimRightFunc(raw, unicode.IsSpace))
	if m == nil || (m[2] == "" && !strings.HasPrefix(m[1], "**")) {
		return termaLine{}, false
	}
	habit := strings.TrimSpace(m[4])
	body := strings.TrimSpace(m[5])
	if strings.Trim(body, labelStyle) == "" || hasPlaceholder(habit) || hasPlaceholder(body) {
		return termaLine{}, false
	}
	return termaLine{Kind: m[3], Habit: habit, Text: body}, true
}

func TermaLines(reply string) string {
	_, block := scanTermaLines(reply)
	return block
}

func scanTermaLines(reply string) ([]termaLine, string) {
	var (
		lines     []termaLine
		keep      []string
		in        bool
		inFence   bool
		fenceChar byte
		fenceLen  int
	)
	for raw := range strings.SplitSeq(newlineReplacer.Replace(reply), "\n") {
		t := strings.TrimSpace(raw)
		if inFence {
			if ch, n := leadingFenceRun(t); ch == fenceChar && n >= fenceLen && strings.TrimSpace(t[n:]) == "" {
				inFence, fenceChar, fenceLen = false, 0, 0
			}
			continue
		}
		if ch, n := leadingFenceRun(t); n >= 3 && (ch != '`' || !strings.ContainsRune(t[n:], '`')) {
			inFence, fenceChar, fenceLen, in = true, ch, n, false
			continue
		}
		if l, ok := parseTermaLine(raw); ok {
			in = true
			lines = append(lines, l)
			keep = append(keep, t)
			continue
		}
		in = in && strings.HasPrefix(t, ">")
		if in {
			keep = append(keep, t)
		}
	}
	return lines, strings.Join(keep, "\n")
}

func leadingFenceRun(s string) (byte, int) {
	if len(s) == 0 {
		return 0, 0
	}
	ch := s[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	return ch, n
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
