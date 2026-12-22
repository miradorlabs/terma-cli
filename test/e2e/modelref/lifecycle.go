package main

import (
	"strings"
	"time"
)

const factReplacement = "replacement"

func openAIDeprecations(text, url string, now time.Time) []observation {
	var out []observation
	announced := ""
	for l := range strings.SplitSeq(text, "\n") {
		if level, h := heading(l); level == 3 {
			announced = isoDate(strings.SplitN(h, ":", 2)[0])
		}
		if !strings.HasPrefix(strings.TrimSpace(l), "|") {
			continue
		}
		rows := table([]string{l})
		if len(rows) != 1 || len(rows[0]) < 3 {
			continue
		}
		row := rows[0]
		shutdown := isoDate(row[0])
		if shutdown == "" {
			continue
		}
		for _, id := range codeSpans(row[1]) {
			f := map[string]any{factRetiresAt: shutdown, factStatus: lifecycle(shutdown, now)}
			setFact(f, factDeprecatedAt, announced)
			setFact(f, factReplacement, plain(row[2]))
			out = append(out, observation{source: "openai-docs", vendor: "openai", id: id, url: url, facts: f})
		}
	}
	return out
}

func lifecycle(shutdown string, now time.Time) string {
	if shutdown <= now.Format(time.DateOnly) {
		return "retired"
	}
	return "deprecated"
}

func googleDeprecations(text, url string, now time.Time) []observation {
	var out []observation
	status := "active"
	pos := 0
	for _, tbl := range embeddedTables(text) {
		for l := range strings.SplitSeq(text[pos:tbl.start], "\n") {
			if level, h := heading(l); level == 2 {
				status = "active"
			} else if level == 3 {
				switch lh := strings.ToLower(h); {
				case strings.Contains(lh, "preview"):
					status = "preview"
				case strings.Contains(lh, "deprecated"):
					status = "deprecated"
				}
			}
		}
		pos = tbl.end
		if len(tbl.rows) < 2 {
			continue
		}
		col := map[string]int{}
		for i, h := range tbl.rows[0] {
			col[strings.ToLower(plain(h))] = i
		}
		mi, ok := col["model"]
		if !ok {
			continue
		}
		by := func(row []string, name string) string {
			if i, ok := col[name]; ok {
				return cell(row, i)
			}
			return ""
		}
		for _, row := range tbl.rows[1:] {
			ids := codeSpans(cell(row, mi))
			if len(ids) == 0 {
				continue
			}
			f := map[string]any{}
			setFact(f, factReleasedAt, isoDate(by(row, "release date")))
			shutdown := isoDate(by(row, "shutdown date"))
			st := status
			if shutdown != "" {
				f[factRetiresAt] = shutdown
				if st == "deprecated" {
					st = lifecycle(shutdown, now)
				}
			}
			f[factStatus] = st
			setFact(f, factReplacement, plain(by(row, "recommended replacement")))
			out = append(out, observation{source: "google-docs", vendor: "google", id: ids[0], url: url, facts: f})
		}
	}
	return out
}

func cell(row []string, i int) string {
	if i < len(row) {
		return row[i]
	}
	return ""
}
