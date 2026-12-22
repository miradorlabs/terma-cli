package main

import (
	"html"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func tokenCount(s string) (int64, bool) {
	m := reTokens.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	num := strings.ReplaceAll(m[1], ",", "")
	f, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0, false
	}
	switch strings.ToUpper(m[2]) {
	case "K":
		f *= 1_000
	case "M":
		f *= 1_000_000
	}
	return int64(math.Round(f)), true
}

var reTokens = regexp.MustCompile(`(\d[\d,]*(?:\.\d+)?)\s*([KkMm])?\b`)

var months = map[string]time.Month{}

func init() {
	for m := time.January; m <= time.December; m++ {
		name := strings.ToLower(m.String())
		months[name] = m
		months[name[:3]] = m
	}
	months["sept"] = time.September
}

func isoDate(s string) string {
	s = strings.TrimSpace(s)
	if m := reISODate.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	if m := reMonthDayYear.FindStringSubmatch(s); m != nil {
		if mo, ok := months[strings.ToLower(strings.TrimSuffix(m[1], "."))]; ok {
			d, _ := strconv.Atoi(m[2])
			y, _ := strconv.Atoi(m[3])
			return time.Date(y, mo, d, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		}
	}
	if m := reMonthYear.FindStringSubmatch(s); m != nil {
		if mo, ok := months[strings.ToLower(strings.TrimSuffix(m[1], "."))]; ok {
			y, _ := strconv.Atoi(m[2])
			return time.Date(y, mo, 1, 0, 0, 0, 0, time.UTC).Format("2006-01")
		}
	}
	return ""
}

var (
	reISODate      = regexp.MustCompile(`\b(\d{4}-\d{2}(?:-\d{2})?)(?:T|\b)`)
	reMonthDayYear = regexp.MustCompile(`\b([A-Za-z]{3,9}\.?)\s+(\d{1,2}),?\s+(\d{4})\b`)
	reMonthYear    = regexp.MustCompile(`\b([A-Za-z]{3,9}\.?)\s+(\d{4})\b`)
)

func table(lines []string) [][]string {
	var rows [][]string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.ReplaceAll(l, `\|`, "\x00"), "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(strings.ReplaceAll(cells[i], "\x00", "|"))
		}
		if reSeparator.MatchString(l) {
			continue
		}
		rows = append(rows, cells)
	}
	return rows
}

var reSeparator = regexp.MustCompile(`^\|[\s:|-]+\|$`)

func tables(text string) [][][]string {
	var out [][][]string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			if t := table(cur); len(t) > 0 {
				out = append(out, t)
			}
			cur = nil
		}
	}
	for l := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "|") {
			cur = append(cur, l)
			continue
		}
		flush()
	}
	flush()
	return out
}

type tableSpan struct {
	start int
	end   int
	rows  [][]string
}

var (
	reEmbeddedTable = regexp.MustCompile(`(?is)\{% table(?:\s+[^%]*)?\s*%\}(.*?)\{% /table %\}|<table\b[^>]*>(.*?)</table>`)
	reMarkdocCell   = regexp.MustCompile(`(?m)^  \* ?`)
	reHTMLRow       = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</tr>`)
	reHTMLCell      = regexp.MustCompile(`(?is)<th\b[^>]*>(.*?)</th>|<td\b[^>]*>(.*?)</td>`)
)

func firstGroup(s string, loc []int) string {
	for i := 2; i+1 < len(loc); i += 2 {
		if loc[i] >= 0 {
			return s[loc[i]:loc[i+1]]
		}
	}
	return ""
}

func embeddedTables(text string) []tableSpan {
	var out []tableSpan
	for _, loc := range reEmbeddedTable.FindAllStringSubmatchIndex(text, -1) {
		var rows [][]string
		if loc[2] >= 0 {
			rows = markdocRows(text[loc[2]:loc[3]])
		} else if loc[4] >= 0 {
			rows = htmlRows(text[loc[4]:loc[5]])
		}
		if len(rows) > 0 {
			out = append(out, tableSpan{start: loc[0], end: loc[1], rows: rows})
		}
	}
	return out
}

func markdocRows(body string) [][]string {
	var rows [][]string
	for _, part := range strings.Split(body, "\n  ---") {
		var cells []string
		for _, c := range reMarkdocCell.Split(part, -1)[1:] {
			cells = append(cells, strings.TrimSpace(c))
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	return rows
}

func htmlRows(body string) [][]string {
	var rows [][]string
	for _, rm := range reHTMLRow.FindAllStringSubmatch(body, -1) {
		var cells []string
		for _, loc := range reHTMLCell.FindAllStringSubmatchIndex(rm[1], -1) {
			raw := strings.ReplaceAll(html.UnescapeString(firstGroup(rm[1], loc)), "\u00a0", " ")
			cells = append(cells, strings.TrimSpace(raw))
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	return rows
}

func section(text, title string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		level, name := heading(l)
		if level == 0 || !strings.EqualFold(name, title) {
			continue
		}
		var out []string
		for _, m := range lines[i+1:] {
			if lv, _ := heading(m); lv != 0 && lv <= level {
				break
			}
			out = append(out, m)
		}
		return strings.Join(out, "\n")
	}
	return ""
}

func heading(l string) (int, string) {
	n := 0
	for n < len(l) && l[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || n >= len(l) || l[n] != ' ' {
		return 0, ""
	}
	name := strings.TrimSpace(l[n:])
	if i := strings.Index(name, "{%"); i >= 0 {
		name = strings.TrimSpace(name[:i])
	}
	if i := strings.Index(name, "{#"); i >= 0 {
		name = strings.TrimSpace(name[:i])
	}
	return n, name
}

func bullets(text string) []string {
	var out []string
	for l := range strings.SplitSeq(text, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") {
			out = append(out, plain(t[2:]))
		}
	}
	return out
}

var (
	reLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	reTag  = regexp.MustCompile(`\{%[^%]*%\}`)
	reHTML = regexp.MustCompile(`<[^>]+>`)
)

func plain(s string) string {
	s = reLink.ReplaceAllString(s, "$1")
	s = reTag.ReplaceAllString(s, "")
	s = reHTML.ReplaceAllString(s, " ")
	s = strings.NewReplacer("`", "", "**", "", "__", "", "\\_", "_").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func codeSpans(s string) []string {
	var out []string
	for _, m := range reCode.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

var reCode = regexp.MustCompile("`([^`]+)`")

func words(s string) []string {
	s = strings.NewReplacer("`", "", " and ", ",", " or ", ",", "/", ",").Replace(plain(s))
	var out []string
	for w := range strings.SplitSeq(s, ",") {
		w = strings.ToLower(strings.TrimSpace(w))
		w = strings.TrimSuffix(w, ".")
		if w != "" && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

func names(text, id, name string) bool {
	for _, n := range []string{id, name} {
		if n != "" && wholeIn(text, n) {
			return true
		}
	}
	return false
}

func wholeIn(text, n string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], n)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(n)
		before := start == 0 || !nameChar(text[start-1])
		after := end == len(text) || !nameChar(text[end]) && !(text[end] == '.' && end+1 < len(text) && isDigit(text[end+1]))
		if before && after {
			return true
		}
		i = start + 1
	}
}

func nameChar(c byte) bool {
	return c == '-' || c == '_' || isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func norm(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	id = strings.TrimPrefix(id, "models/")
	return strings.ReplaceAll(id, ".", "-")
}
