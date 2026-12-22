package main

import (
	"context"
	"strings"
	"time"
)

type dateState struct {
	now       time.Time
	year      int
	lastMonth int
}

func changelogEntries(ctx context.Context, c *client, v *vendor, now time.Time) ([]ChangelogEntry, error) {
	if v.changelogMD == "" {
		return nil, nil
	}
	text, err := c.text(ctx, v.changelogMD)
	if err != nil {
		return nil, err
	}
	return splitChangelog(text, v, now), nil
}

func splitChangelog(text string, v *vendor, now time.Time) []ChangelogEntry {
	st := &dateState{now: now}
	var out []ChangelogEntry
	date := ""
	dateLevel := 0
	var body []string
	flush := func() {
		if date != "" {
			for _, item := range changelogItems(body) {
				out = append(out, ChangelogEntry{Date: date, URL: v.changelogURL, Text: item})
			}
		}
		body = nil
	}
	for l := range strings.SplitSeq(text, "\n") {
		if level, h := heading(l); level > 0 {
			if d := v.changelogDate(h, level, st); d != "" {
				flush()
				date, dateLevel = d, level
				continue
			}
			if date != "" && level <= dateLevel {
				flush()
				date = ""
				continue
			}
		}
		body = append(body, l)
	}
	flush()
	return out
}

func changelogItems(lines []string) []string {
	var items []string
	var cur []string
	inList := false
	flush := func() {
		if t := strings.TrimSpace(strings.Join(cur, "\n")); t != "" {
			items = append(items, t)
		}
		cur = nil
	}
	for _, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "- "):
			if !strings.HasPrefix(l, " ") || !inList {
				flush()
			}
			inList = true
			cur = append(cur, l)
		case strings.HasPrefix(t, "#"):
			flush()
			inList = false
			cur = append(cur, l)
		case t == "" && inList:
			cur = append(cur, l)
		default:
			cur = append(cur, l)
		}
	}
	flush()
	return items
}

func mentions(entries []ChangelogEntry, id, name string) []ChangelogEntry {
	out := []ChangelogEntry{}
	for _, e := range entries {
		if names(e.Text, id, name) {
			out = append(out, e)
		}
	}
	return out
}
