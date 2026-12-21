package coach

import (
	"regexp"
	"strings"
)

var (
	codeLabelLineRe = regexp.MustCompile("^>[ \t]*`::[ \t]*Terma (check-in|suggestion|tip)(?:[ \t]*\u00b7[ \t]*(?P<habit>[^`:\n]{1,60}))?:?`:?[ \t]*(?P<text>\\S.*)$")
	placeholderRe   = regexp.MustCompile(`<[^<>\n]{1,80}>`)
)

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

func isTermaLine(t string) bool {
	if strings.HasPrefix(t, LinePrefix) || strings.HasPrefix(t, legacyLinePrefix) {
		return true
	}
	m := codeLabelLineRe.FindStringSubmatch(t)
	return m != nil && !hasPlaceholder(m[2]) && !hasPlaceholder(m[3])
}

func TermaLines(reply string) string {
	var keep []string
	in := false
	for l := range strings.SplitSeq(reply, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case isTermaLine(t):
			in = true
			keep = append(keep, t)
		case in && strings.HasPrefix(t, ">"):
			keep = append(keep, t)
		default:
			in = false
		}
	}
	return strings.Join(keep, "\n")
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
