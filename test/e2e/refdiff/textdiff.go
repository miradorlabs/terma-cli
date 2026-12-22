package refdiff

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	diffContext = 3
	longLine    = 300
	maxLCS      = 25_000_000
	maxWordLCS  = 4_000_000
)

func diffLines(s string) []string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		if len(line) <= longLine {
			out = append(out, line)
			continue
		}
		for len(line) > 0 {
			i := strings.Index(line, ". ")
			if i < 0 {
				out = append(out, line)
				break
			}
			out = append(out, line[:i+1])
			line = line[i+2:]
		}
	}
	return out
}

type edit struct {
	op   byte
	text string
}

func sharedEnds(a, b []string) (pre, suf int) {
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	return pre, suf
}

func edits(a, b []string, limit int) []edit {
	pre, suf := sharedEnds(a, b)
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]
	n, m := len(ma), len(mb)
	if n*m > limit {
		out := make([]edit, 0, len(a)+len(b))
		for _, l := range a[:pre] {
			out = append(out, edit{' ', l})
		}
		for _, l := range ma {
			out = append(out, edit{'-', l})
		}
		for _, l := range mb {
			out = append(out, edit{'+', l})
		}
		for _, l := range a[len(a)-suf:] {
			out = append(out, edit{' ', l})
		}
		return out
	}
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if ma[i] == mb[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	out := make([]edit, 0, len(a)+len(b))
	for _, l := range a[:pre] {
		out = append(out, edit{' ', l})
	}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case ma[i] == mb[j]:
			out = append(out, edit{' ', ma[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, edit{'-', ma[i]})
			i++
		default:
			out = append(out, edit{'+', mb[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, edit{'-', ma[i]})
	}
	for ; j < m; j++ {
		out = append(out, edit{'+', mb[j]})
	}
	for _, l := range a[len(a)-suf:] {
		out = append(out, edit{' ', l})
	}
	return out
}

var wordRE = regexp.MustCompile(`[\pL\pN_]+|[^\pL\pN_\s]`)

func (s TextStats) Note() string {
	switch {
	case s.AddedChars == 0 && s.RemovedChars == 0:
		return " (order or spacing only)"
	case s.AddedChars == 1 && s.RemovedChars == 1:
		return " (1 char replaced)"
	case s.AddedChars == s.RemovedChars:
		return fmt.Sprintf(" (%d chars replaced)", s.AddedChars)
	}
	return fmt.Sprintf(" (+%d −%d chars)", s.AddedChars, s.RemovedChars)
}

func changedWords(was, now []string) (removed, added int) {
	pre, suf := sharedEnds(was, now)
	was, now = was[pre:len(was)-suf], now[pre:len(now)-suf]
	if len(was)*len(now) > maxWordLCS {
		return missingFrom(now, was), missingFrom(was, now)
	}
	for _, w := range edits(was, now, maxWordLCS) {
		switch w.op {
		case '-':
			removed += utf8.RuneCountInString(w.text)
		case '+':
			added += utf8.RuneCountInString(w.text)
		}
	}
	return removed, added
}

func missingFrom(have, words []string) int {
	left := map[string]int{}
	for _, w := range have {
		left[w]++
	}
	chars := 0
	for _, w := range words {
		if left[w]--; left[w] < 0 {
			chars += utf8.RuneCountInString(w)
		}
	}
	return chars
}

func countChanged(es []edit) TextStats {
	balance := map[string]int{}
	for _, e := range es {
		switch e.op {
		case '-':
			balance[strings.TrimSpace(e.text)]--
		case '+':
			balance[strings.TrimSpace(e.text)]++
		}
	}
	var stats TextStats
	var was, now []string
	flush := func() {
		removed, added := changedWords(was, now)
		stats.RemovedChars += removed
		stats.AddedChars += added
		was, now = nil, nil
	}
	for _, e := range es {
		key := strings.TrimSpace(e.text)
		switch {
		case e.op == ' ':
			flush()
		case e.op == '-' && balance[key] < 0:
			balance[key]++
			was = append(was, wordRE.FindAllString(e.text, -1)...)
		case e.op == '+' && balance[key] > 0:
			balance[key]--
			now = append(now, wordRE.FindAllString(e.text, -1)...)
		}
	}
	flush()
	return stats
}

func unifiedDiff(a, b string) (string, TextStats) {
	es := edits(diffLines(a), diffLines(b), maxLCS)
	stats := countChanged(es)
	if a == b {
		return "", stats
	}
	var sb strings.Builder
	for start := 0; start < len(es); {
		for start < len(es) && es[start].op == ' ' {
			start++
		}
		if start >= len(es) {
			break
		}
		lo := max(0, start-diffContext)
		end := start
		for {
			for end < len(es) && es[end].op != ' ' {
				end++
			}
			next := end
			for next < len(es) && es[next].op == ' ' {
				next++
			}
			if next < len(es) && next-end <= 2*diffContext {
				end = next
				continue
			}
			break
		}
		hi := min(len(es), end+diffContext)
		aStart, bStart := 1, 1
		for _, e := range es[:lo] {
			if e.op != '+' {
				aStart++
			}
			if e.op != '-' {
				bStart++
			}
		}
		aLen, bLen := 0, 0
		for _, e := range es[lo:hi] {
			if e.op != '+' {
				aLen++
			}
			if e.op != '-' {
				bLen++
			}
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", aStart, aLen, bStart, bLen)
		for _, e := range es[lo:hi] {
			sb.WriteByte(e.op)
			sb.WriteString(e.text)
			sb.WriteByte('\n')
		}
		start = hi
	}
	return sb.String(), stats
}
