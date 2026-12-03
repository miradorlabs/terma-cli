package doctor

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

func policyDate(t routing.Project, now time.Time) string {
	at := t.Policy.UpdatedAt.Local()
	switch {
	case t.Policy.UpdatedAt.IsZero():
		return "update date unknown"
	case at.Year() == now.Local().Year():
		return "updated " + at.Format("2 Jan 15:04")
	}
	return "updated " + at.Format("2 Jan 2006")
}

func ProjectRows(r Routing, now time.Time) []Row {
	var rows []Row
	for _, s := range r.projectSections(now) {
		label := s.Title
		for _, l := range s.Lines {
			v := strings.Repeat("  ", l.Depth) + l.Text
			if l.Note != "" {
				v += " (" + l.Note + ")"
			}
			rows = append(rows, Row{label, v})
			label = ""
		}
	}
	return rows
}

func (r Routing) projectSections(now time.Time) []Section {
	projects := Section{Title: "Where your data goes"}
	if r.unusable() || len(r.State.Projects) == 0 {
		c := ProjectsCheck(r, now)
		projects.Lines = []Line{{Mark: markOf(c.Status), Text: c.Detail}}
		return []Section{projects}
	}
	for _, t := range r.State.Projects {
		projects.Lines = append(projects.Lines, r.projectLine(t, now))
		projects.Lines = append(projects.Lines, capEntries(collectedLines(t), maxListed)...)
	}
	projects.Lines = append(projects.Lines, r.blockedLines()...)
	return []Section{projects}
}

func (r Routing) projectLine(t routing.Project, now time.Time) Line {
	l := Line{Mark: MarkOK, Text: r.label(t), Note: policyDate(t, now)}
	switch t.StateAt(now) {
	case routing.Expired:
		l.Mark, l.Note = MarkWarn, "policy out of date, its repositories wait"
	case routing.SignInNeeded:
		l.Mark, l.Note = MarkWarn, "sign in again to send"
	case routing.Suspended:
		l.Mark, l.Note = MarkFail, "refused once, its repositories wait"
	case routing.Refused:
		l.Mark, l.Note = MarkFail, refusedNote(t.LastError)
	default:
		switch {
		case t.Policy.Unset:
			l.Note = "no collection policy yet"
		case !t.Policy.Global() && len(policyEntries(t)) == 0:
			l.Note = "no repositories yet"
		}
	}
	return l
}

func refusedNote(c routing.ErrorClass) string {
	switch c {
	case routing.OrgAccessLost:
		return "no access to this organization, skipped"
	case routing.Terminal:
		return "project removed, skipped"
	}
	return "refused, skipped"
}

func collectedLines(t routing.Project) []Line {
	var out []Line
	for _, e := range policyEntries(t) {
		out = append(out, Line{Depth: 1, Text: e.Raw})
	}
	if t.Personal && t.Policy.Global() {
		out = append(out, Line{Depth: 1, Text: "everything"})
	}
	return out
}

const maxListed = 5

func capEntries(lines []Line, n int) []Line {
	if len(lines) <= n {
		return lines
	}
	more := Line{Depth: 1, Text: fmt.Sprintf("+ %d more", len(lines)-n), Quiet: true}
	if slices.ContainsFunc(lines[n:], func(l Line) bool { return l.Mark == MarkWarn }) {
		more.Mark = MarkWarn
	}
	return append(lines[:n:n], more)
}

func (r Routing) blockedLines() []Line {
	var out []Line
	for _, k := range slices.Sorted(maps.Keys(r.Blocked)) {
		n := r.Blocked[k]
		what := fmt.Sprintf("%d %s", n, pick(n == 1, "record", "records"))
		if kind, name, _ := strings.Cut(k, ":"); kind == "project" {
			what += " for a project no longer set up"
			if t, ok := r.State.Project(name); ok {
				what = fmt.Sprintf("%d %s for %s", n, pick(n == 1, "record", "records"), r.label(t))
			}
		}
		out = append(out, Line{Mark: MarkWarn, Text: what + " could not be sent"})
	}
	return out
}

func policyEntries(t routing.Project) []routing.Entry {
	if t.Policy.Global() || t.Policy.Unset {
		return nil
	}
	var out []routing.Entry
	for _, raw := range t.Policy.Repositories {
		if e, ok := routing.ParseEntry(raw, t.Policy.Wildcards); ok {
			out = append(out, e)
		}
	}
	return out
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
