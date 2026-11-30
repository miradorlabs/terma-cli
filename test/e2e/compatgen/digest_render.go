package main

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

const maxListed = 12

const (
	addedMark   = "🟢"
	removedMark = "🔴"
)

var marks = map[string]string{"+": addedMark + " ", "-": removedMark + " "}

func signed(sign, name string) string {
	return "`" + sign + name + "`"
}

func (h HarnessDrift) headline() string {
	if h.First {
		build := h.Version
		if h.Unreached != "" {
			build += " (" + h.Unreached + ", run tonight, was not reached)"
		}
		first := fmt.Sprintf("%s %s: first census, %s, %s", h.Name, build, plural(h.Surfaces, "surface"), plural(h.Keys, "key"))
		if h.Partial {
			first += ", census partial (a scenario failed)"
		}
		return first
	}
	build := h.build("")
	var parts []string
	for _, p := range []struct {
		n         int
		one, many string
	}{
		{len(h.NewSurfaces), "new surface", "new surfaces"}, {len(h.Added), "new field", "new fields"},
		{len(h.Removed), "removed field", "removed fields"},
		{len(h.Unseen), "surface no longer sent", "surfaces no longer sent"},
		{len(h.Withheld), "newly withheld field", "newly withheld fields"},
	} {
		switch {
		case p.n == 1:
			parts = append(parts, "1 "+p.one)
		case p.n > 1:
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.many))
		}
	}
	switch {
	case h.Partial && h.Judged != "":
		parts = append(parts, "census partial (a scenario failed), removals judged on "+h.Judged)
	case h.Partial:
		parts = append(parts, "census partial (a scenario failed), nothing judged removed")
	}
	if len(parts) == 0 {
		parts = append(parts, "no field changes")
	}
	return h.Name + " " + build + ": " + strings.Join(parts, ", ")
}

func (h HarnessDrift) build(newBuild string) string {
	var notes []string
	switch {
	case h.Unreached == h.Previous && h.Unreached != "":
		notes = append(notes, h.Unreached+", the newest censused before, was not reached")
	case h.Unreached != "":
		notes = append(notes, h.Unreached+", run tonight, was not reached")
	case h.Previous != h.Version:
		notes = append(notes, newBuild+"was "+h.Previous)
	}
	switch {
	case h.Earlier != "" && h.EarlierPartial:
		notes = append(notes, "judged against "+h.Earlier+"'s earlier nights, its census tonight partial")
	case h.Earlier != "":
		notes = append(notes, "judged against "+h.Earlier+"'s earlier nights, not censused tonight")
	case h.Since != "":
		notes = append(notes, "judged against "+h.Since+", censused whole")
	}
	if len(notes) == 0 {
		return h.Version
	}
	return h.Version + " (" + strings.Join(notes, "; ") + h.compareLink() + ")"
}

func (h HarnessDrift) compareLink() string {
	if h.Compare == "" {
		return ""
	}
	return ", " + link(h.Compare, "diff")
}

func link(url, text string) string { return "\x00" + url + "\x01" + text + "\x02" }

var linkMark = regexp.MustCompile("\x00([^\x01]*)\x01([^\x02]*)\x02")

func renderLinks(s string, slack bool) string {
	if slack {
		return linkMark.ReplaceAllString(s, "<$1|$2>")
	}
	return linkMark.ReplaceAllString(s, "[$2]($1)")
}

type detail int

const (
	allLinks detail = iota
	oneLink
	noLinks
)

func (s *SourceSays) note(d detail) string {
	if s == nil {
		return ""
	}
	refs := func(rs []SourceRef, more int) string {
		if d == noLinks {
			return ""
		}
		if d == oneLink && len(rs) > 1 {
			rs, more = rs[:1], more+len(rs)-1
		}
		var out []string
		for _, r := range rs {
			out = append(out, link(r.URL, fmt.Sprintf("%s:%d", path.Base(r.Path), r.Line)))
		}
		if more > 0 {
			out = append(out, fmt.Sprintf("+%d more", more))
		}
		return strings.Join(out, ", ")
	}
	says := func(verdict string, rs []SourceRef, more int) string {
		if r := refs(rs, more); r != "" {
			return " · " + verdict + ": " + r
		}
		return " · " + verdict
	}
	switch {
	case !s.Gone:
		if r := refs(s.Refs, s.More); r != "" {
			return " · " + r
		}
		return ""
	case len(s.Refs) > 0:
		return says("still in "+s.Version+"'s source", s.Refs, s.More)
	case len(s.Before) > 0:
		return says("gone from "+s.Version+"'s source, was in "+s.Previous+"'s", s.Before, s.BeforeMore)
	case s.Previous == "":
		return " · not named in " + s.Version + "'s source"
	}
	return " · named in neither build's source"
}

func goneIn(in, back string) string {
	switch {
	case in == "":
		return ""
	case back != "":
		return " (gone in " + in + ", back in " + back + ")"
	}
	return " (gone in " + in + ")"
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func listed(lines []string) []string {
	if len(lines) <= maxListed {
		return lines
	}
	return append(slices.Clip(lines[:maxListed]), fmt.Sprintf("… and %d more", len(lines)-maxListed))
}

func changeLines(cs []FieldChange, sign string, withClass bool, d detail) []string {
	var out []string
	for _, c := range cs {
		line := signed(sign, c.Key) + " on `" + c.Surface + "`"
		if withClass && c.Class != "" {
			line += " (" + classLabel[c.Class] + ")"
		}
		if c.From != "" {
			line += " (in " + c.From + ")"
		}
		line += goneIn(c.In, c.Back)
		out = append(out, line+c.Source.note(d))
	}
	return listed(out)
}

func surfaceLines(ss []SurfaceChange, d detail) []string {
	var out []string
	for _, s := range ss {
		in := ""
		if s.From != "" {
			in = ", in " + s.From
		}
		out = append(out, fmt.Sprintf("%s (%s, %d new%s)%s", signed("+", s.Surface), plural(s.Keys, "key"), s.NewKeys, in, s.Source.note(d)))
	}
	return listed(out)
}

func goneLines(ss []GoneSurface, d detail) []string {
	var out []string
	for _, s := range ss {
		line := signed("-", s.Surface)
		line += goneIn(s.In, s.Back)
		out = append(out, line+s.Source.note(d))
	}
	return listed(out)
}

type section struct {
	title string
	lines []string
	sign  string
}

func (h HarnessDrift) sections(d detail) []section {
	return []section{
		{"New surfaces", surfaceLines(h.NewSurfaces, d), "+"},
		{"New fields", changeLines(h.Added, "+", true, d), "+"},
		{"Removed fields", changeLines(h.Removed, "-", true, d), "-"},
		{"Surfaces no longer sent", goneLines(h.Unseen, d), "-"},
		{"Newly withheld by the relay, unclassified", changeLines(h.Withheld, "", false, d), ""},
	}
}

func (c CompatChange) line() string {
	from := c.From
	if from == "" {
		from = "new build"
	}
	return fmt.Sprintf("%s %s · %s · %s: %s → %s", harnessName(c.Harness), c.Version, platformShort(c.Platform), capabilityLabel(c.Capability), from, c.To)
}

func (d Drift) alarms() []string {
	var out []string
	if d.NoCensus {
		out = append(out, "No field census reached the digest: the job that takes it failed before writing it, or could not classify it. See the run.")
	}
	if len(d.Missing) > 0 {
		out = append(out, "No census this night of "+strings.Join(d.Missing, ", ")+": censused within the week or run tonight, its tests did not run or failed before the census, or its exporter sent nothing.")
	}
	return out
}

func (d Drift) stillWithheld() string {
	var parts []string
	for _, h := range d.Harnesses {
		keys := map[string]bool{}
		for _, c := range h.StillWithheld {
			keys["`"+c.Key+"`"] = true
		}
		if len(keys) > 0 {
			parts = append(parts, h.Name+": "+strings.Join(slices.Sorted(maps.Keys(keys)), ", "))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Still withheld as unclassified, until each is classified: " + strings.Join(parts, "; ") + "."
}

func (d Drift) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Harness drift — %s\n\n", d.GeneratedAt.Format("2006-01-02"))
	for _, a := range d.alarms() {
		b.WriteString("**" + a + "**\n\n")
	}
	b.WriteString("## Does each harness send all the telemetry terma expects?\n\n")
	if len(d.Status) == 0 {
		b.WriteString("No harness was tested tonight.\n\n")
	}
	for _, l := range d.statusLines(func(s string) string { return "**" + s + "**" }) {
		b.WriteString("- " + l + "\n")
	}
	if len(d.Status) > 0 {
		b.WriteString("\n")
	}
	var notes []string
	if d.Quiet() {
		notes = append(notes, "No changes: every field and capability as the catalog and history have them.")
	}
	for _, n := range []string{d.newFields(), d.metUnclassified(), d.stillWithheld()} {
		if n != "" {
			notes = append(notes, n)
		}
	}
	if len(notes) > 0 {
		b.WriteString("## To note\n\n" + strings.Join(notes, "\n\n") + "\n\n")
	}
	for _, h := range d.Harnesses {
		if !h.changed() {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n", h.headline())
		for _, sec := range h.sections(allLinks) {
			if len(sec.lines) == 0 {
				continue
			}
			fmt.Fprintf(&b, "**%s**\n\n", sec.title)
			for _, l := range sec.lines {
				mark := marks[sec.sign]
				if strings.HasPrefix(l, "… and ") {
					mark = ""
				}
				b.WriteString("- " + mark + l + "\n")
			}
			b.WriteString("\n")
		}
	}
	if compat := d.otherCompat(); len(compat) > 0 {
		b.WriteString("## Compatibility changes\n\n")
		for _, c := range compat {
			b.WriteString("- " + c.line() + "\n")
		}
		b.WriteString("\n")
	}
	for _, e := range d.SourceErrors {
		b.WriteString("_Source links left out: " + e + "._\n\n")
	}
	if d.Link != "" {
		fmt.Fprintf(&b, "[The run](%s)\n", d.Link)
	}
	return renderLinks(b.String(), false)
}
