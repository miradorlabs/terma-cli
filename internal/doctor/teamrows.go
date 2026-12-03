package doctor

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

const OrderChanges = "policies can change at any time: the most recently updated policy wins an overlap, so this order changes whenever a project updates its policy"

const orderNote = "Projects are tried in order. The newest policy wins a shared repository."

func PolicyAge(t routing.Team) string {
	switch {
	case t.Personal:
		return "last, collects what no other project does"
	case t.Policy.UpdatedAt.IsZero():
		return "policy update time unknown"
	}
	return "policy updated " + t.Policy.UpdatedAt.Local().Format("2 Jan 2006 15:04")
}

func policyDate(t routing.Team, now time.Time) string {
	at := t.Policy.UpdatedAt.Local()
	switch {
	case t.Personal:
		return "always last"
	case t.Policy.UpdatedAt.IsZero():
		return "update date unknown"
	case at.Year() == now.Local().Year():
		return "updated " + at.Format("2 Jan 15:04")
	}
	return "updated " + at.Format("2 Jan 2006")
}

func TeamRows(r Routing, now time.Time) []Row {
	var rows []Row
	for _, s := range r.teamSections(now) {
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

func (r Routing) teamSections(now time.Time) []Section {
	teams := Section{Title: "Where your data goes"}
	if r.unusable() || len(r.State.Teams) == 0 {
		c := TeamsCheck(r, now)
		teams.Lines = []Line{{Mark: markOf(c.Status), Text: c.Detail}}
		return []Section{teams}
	}
	order := routing.Order(r.State)
	collected := r.collected(order)
	numbered := len(order) > 1
	for i, t := range order {
		teams.Lines = append(teams.Lines, r.teamLine(t, pick(numbered, fmt.Sprintf("%d. ", i+1), ""), now))
		teams.Lines = append(teams.Lines, capEntries(collected[t.EnrollmentID], maxListed)...)
	}
	for _, t := range r.State.Teams {
		if !slices.ContainsFunc(order, func(o routing.Team) bool { return o.EnrollmentID == t.EnrollmentID }) {
			teams.Lines = append(teams.Lines, r.teamLine(t, "", now))
		}
	}
	teams.Lines = append(teams.Lines, r.blockedLines()...)
	if orgs := len(order) - pick(len(order) > 0 && order[len(order)-1].Personal, 1, 0); orgs > 1 {
		teams.Footnote = orderNote
	}
	return []Section{teams}
}

func (r Routing) teamLine(t routing.Team, number string, now time.Time) Line {
	l := Line{Mark: MarkOK, Text: number + r.label(t), Note: policyDate(t, now)}
	switch t.StateAt(now) {
	case routing.Expired:
		l.Mark, l.Note = MarkWarn, "policy out of date, its repositories wait"
	case routing.SignInNeeded:
		l.Mark, l.Note = MarkWarn, "sign in again to send"
	case routing.Suspended:
		l.Mark, l.Note = MarkFail, "refused once, its repositories wait"
	case routing.Refused:
		l.Mark, l.Note = MarkFail, refusedNote(t.LastError)
	case routing.Contradicted:
		l.Mark, l.Note = MarkFail, contradictionNote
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
		return "no access to this workspace, skipped"
	case routing.Terminal:
		return "project removed, skipped"
	}
	return "refused, skipped"
}

func (r Routing) collected(order []routing.Team) map[string][]Line {
	out := map[string][]Line{}
	for i, t := range order {
		for _, e := range policyEntries(t) {
			first := func(covers func(routing.Entry) bool) int {
				return slices.IndexFunc(order[:i], func(o routing.Team) bool { return slices.ContainsFunc(policyEntries(o), covers) })
			}
			l := Line{Depth: 1, Text: e.Raw}
			if at := first(func(oe routing.Entry) bool { return oe.Contains(e) }); at >= 0 {
				l.Mark, l.Note = MarkWarn, "collected by "+r.short(order[at])
			} else if at := first(e.Overlaps); at >= 0 {
				l.Mark, l.Note = MarkWarn, "partly collected by "+r.short(order[at])
			}
			out[t.EnrollmentID] = append(out[t.EnrollmentID], l)
		}
	}
	if n := len(order); n > 0 && order[n-1].Personal && order[n-1].Policy.Global() {
		id := order[n-1].EnrollmentID
		out[id] = append(out[id], Line{Depth: 1, Text: "everything else"})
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
		if kind, name, _ := strings.Cut(k, ":"); kind == "team" {
			what += " for a project no longer ticked"
			if t, ok := r.State.Team(name); ok {
				what = fmt.Sprintf("%d %s for %s", n, pick(n == 1, "record", "records"), r.label(t))
			}
		}
		out = append(out, Line{Mark: MarkWarn, Text: what + " could not be sent"})
	}
	return out
}

func policyEntries(t routing.Team) []routing.Entry {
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

func (r Routing) short(t routing.Team) string {
	full := r.label(t)
	name := cmp.Or(r.Teams[t.TeamID], t.TeamID)
	if t.Personal || !strings.HasSuffix(full, name) {
		return full
	}
	for _, o := range r.State.Teams {
		if o.EnrollmentID != t.EnrollmentID && !o.Personal && cmp.Or(r.Teams[o.TeamID], o.TeamID) == name {
			return full
		}
	}
	return name
}
