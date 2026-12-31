package trailer

import (
	"regexp"
	"strings"
)

const (
	KeySessionID = "Agent-Session-Id"
	KeyTool      = "Agent-Tool"
)

const NoComments = "\x00"

func OnlyScissors(commentChar string) string { return NoComments + commentChar }

func cutsHere(line, commentChar string) bool {
	return commentChar != NoComments && strings.HasPrefix(line, strings.TrimPrefix(commentChar, NoComments)) && strings.Contains(line, scissors)
}

type Trailer struct {
	SessionID string
	Tool      string
}

func (t Trailer) Agent() (agent, version string) {
	agent, version, _ = strings.Cut(t.Tool, "/")
	return agent, version
}

func (t Trailer) key() [2]string {
	agent, _ := t.Agent()
	return [2]string{agent, t.SessionID}
}

var trailerLine = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]*):[ \t]*(.*)$`)

const scissors = " ------------------------ >8 ------------------------"

func Format(t Trailer) []string {
	lines := []string{KeySessionID + ": " + oneLine(t.SessionID)}
	if tool := oneLine(t.Tool); tool != "" {
		lines = append(lines, KeyTool+": "+tool)
	}
	return lines
}

func oneLine(v string) string {
	if !strings.ContainsAny(v, "\r\n") {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(v))
}

func Parse(message, commentChar string) []Trailer {
	body, _ := splitComments(message, commentChar)
	var out []Trailer
	for line := range strings.SplitSeq(body, "\n") {
		m := trailerLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key, value := m[1], strings.TrimSpace(m[2])
		switch {
		case strings.EqualFold(key, KeySessionID) && value != "":
			out = append(out, Trailer{SessionID: value})
		case strings.EqualFold(key, KeyTool) && len(out) > 0 && out[len(out)-1].Tool == "":
			out[len(out)-1].Tool = value
		}
	}
	return out
}

func Stamp(message string, sessions []Trailer, commentChar string) (string, bool) {
	present := map[[2]string]bool{}
	for _, t := range Parse(message, commentChar) {
		present[t.key()] = true
	}
	var lines []string
	for _, s := range sessions {
		if strings.ContainsAny(s.SessionID, "\r\n") {
			continue
		}
		s = Trailer{SessionID: oneLine(s.SessionID), Tool: oneLine(s.Tool)}
		if s.SessionID == "" || present[s.key()] {
			continue
		}
		present[s.key()] = true
		lines = append(lines, Format(s)...)
	}
	if len(lines) == 0 {
		return message, false
	}

	body, tail := splitComments(message, commentChar)
	body = strings.TrimRight(body, " \t\r\n")

	var b strings.Builder
	if body == "" {
		b.WriteString(strings.Join(lines, "\n"))
	} else {
		b.WriteString(body)
		if isTrailerBlock(lastParagraph(body)) {
			b.WriteString("\n")
		} else {
			b.WriteString("\n\n")
		}
		b.WriteString(strings.Join(lines, "\n"))
	}
	b.WriteString("\n")
	if tail != "" {
		b.WriteString(tail)
	}
	return b.String(), true
}

const signOff = "Signed-off-by: "

func Content(message, commentChar string) string {
	if commentChar == "" {
		commentChar = "#"
	}
	var kept []string
	for line := range strings.SplitSeq(message, "\n") {
		if cutsHere(line, commentChar) {
			break
		}
		if strings.HasPrefix(line, commentChar) {
			continue
		}
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, signOff) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func AboveScissors(message, commentChar string) string {
	end := 0
	for line := range strings.SplitAfterSeq(message, "\n") {
		if cutsHere(strings.TrimRight(line, "\r\n"), commentChar) {
			return message[:end]
		}
		end += len(line)
	}
	return message
}

const autoCommentChars = "#;@!$%^&|:"

func HintChar(message string) string {
	last := ""
	for line := range strings.SplitSeq(message, "\n") {
		if strings.TrimSpace(line) != "" {
			last = line
		}
		if prefix, ok := strings.CutSuffix(strings.TrimRight(line, "\r"), scissors); ok && prefix != "" {
			return prefix
		}
	}
	if last == "" || !strings.Contains(autoCommentChars, last[:1]) {
		return "#"
	}
	return last[:1]
}

func HasEditorHints(message, commentChar string) bool {
	if commentChar == "" {
		commentChar = "#"
	}
	for line := range strings.SplitSeq(message, "\n") {
		if line == commentChar || line == commentChar+scissors {
			return true
		}
	}
	return false
}

func splitComments(message, commentChar string) (body, tail string) {
	if commentChar == "" {
		commentChar = "#"
	}
	lines := strings.Split(message, "\n")
	cut := len(lines)
	for i, line := range lines {
		if cutsHere(line, commentChar) {
			cut = i
			break
		}
	}
	for cut > 0 {
		line := lines[cut-1]
		if strings.HasPrefix(line, commentChar) || strings.TrimSpace(line) == "" {
			cut--
			continue
		}
		break
	}
	body = strings.Join(lines[:cut], "\n")
	tail = strings.Join(lines[cut:], "\n")
	return body, tail
}

func lastParagraph(body string) []string {
	lines := strings.Split(body, "\n")
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	start := end
	for start > 0 && strings.TrimSpace(lines[start-1]) != "" {
		start--
	}
	return lines[start:end]
}

func isTrailerBlock(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	trailers := 0
	for _, line := range lines {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		if !trailerLine.MatchString(line) {
			return false
		}
		trailers++
	}
	return trailers > 0 && (len(lines) != 1 || !looksLikeSubject(lines[0]))
}

func looksLikeSubject(line string) bool {
	m := trailerLine.FindStringSubmatch(line)
	if m == nil {
		return true
	}
	token := m[1]
	return !strings.Contains(token, "-") && strings.ToLower(token) == token
}
