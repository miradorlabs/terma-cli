package refdiff

import (
	"strings"
	"unicode/utf8"
)

func BoundedNote(url, text string) *ChangelogNote {
	note := &ChangelogNote{URL: url}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if len(line) > MaxChangelogLine {
			lines[i] = truncateUTF8(line, MaxChangelogLine-len("…")) + "…"
			note.Truncated = true
		}
	}
	var sb strings.Builder
	for i, line := range lines {
		if sb.Len()+len(line)+1 > MaxChangelogText {
			note.Truncated = true
			break
		}
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(line)
	}
	note.Text = sb.String()
	return note
}

func (n ChangelogNote) Bounded() ChangelogNote {
	b := BoundedNote(n.URL, n.Text)
	b.Truncated = b.Truncated || n.Truncated
	return *b
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
