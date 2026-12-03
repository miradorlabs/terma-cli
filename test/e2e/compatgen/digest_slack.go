package main

import (
	"fmt"
	"slices"
	"strings"
)

const (
	sectionLimit = 2900
	maxBlocks    = 50
	slackBudget  = 30000
)

func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := strings.LastIndexByte(s[:limit], '\n')
	if cut <= 0 {
		cut = limit
		for cut > 0 && s[cut]&0xC0 == 0x80 {
			cut--
		}
		if amp := strings.LastIndexByte(s[:cut], '&'); amp >= 0 && !strings.Contains(s[amp:cut], ";") {
			cut = amp
		}
		if lt := strings.LastIndexByte(s[:cut], '<'); lt >= 0 && !strings.Contains(s[lt:cut], ">") {
			cut = lt
		}
	}
	return s[:cut] + "\n…"
}

func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

const (
	addedColour   = "#2EB67D"
	removedColour = "#E01E5A"
)

var colours = map[string]string{"+": addedColour, "-": removedColour}

type block = map[string]any

func mrkdwn(s string) block { return block{"type": "mrkdwn", "text": s} }

func slackText(s string) string { return renderLinks(slackEscape(s), true) }

func slackSection(s string) block {
	return block{"type": "section", "text": mrkdwn(clip(slackText(s), sectionLimit))}
}

type attachment struct {
	colour string
	texts  []string
}

func (d Drift) slack() map[string]any {
	summary := d.summary()
	blocks := d.slackSummary()
	var harnesses [][]attachment
	for _, h := range d.Harnesses {
		if h.changed() {
			harnesses = append(harnesses, h.slackChanges())
		}
	}
	if len(harnesses) > 0 {
		blocks = append(blocks, block{"type": "divider"}, slackSection("*Field changes by harness*"))
	}
	var atts []attachment
	fit := fitHarnesses(blocks, harnesses)
	for _, a := range fit {
		atts = append(atts, a...)
	}
	if left := len(harnesses) - len(fit); left > 0 {
		more := "1 harness"
		if left > 1 {
			more = fmt.Sprintf("%d harnesses", left)
		}
		atts = append(atts, attachment{"", []string{"_… and " + more + " more, too long for one message: see the run's summary._"}})
	}
	payload := map[string]any{"text": summary, "blocks": blocks}
	if len(atts) > 0 {
		var out []block
		for _, a := range atts {
			var sections []block
			for _, t := range a.texts {
				sections = append(sections, slackSection(t))
			}
			att := block{"blocks": sections}
			if a.colour != "" {
				att["color"] = a.colour
			}
			out = append(out, att)
		}
		payload["attachments"] = out
	}
	return payload
}

func (d Drift) slackSummary() []block {
	blocks := []block{{"type": "header", "text": block{"type": "plain_text", "text": "Harness drift — " + d.GeneratedAt.Format("2006-01-02")}}}
	for _, a := range d.alarms() {
		blocks = append(blocks, slackSection(":warning: *"+a+"*"))
	}
	title := "*Does each harness send all the telemetry terma expects?*"
	if len(d.Status) == 0 {
		blocks = append(blocks, slackSection(title+"\n_No harness was tested tonight._"))
	}
	text := title
	for _, l := range d.statusLines(func(s string) string { return "*" + s + "*" }) {
		if len(slackText(text+"\n"+l)) > sectionLimit {
			blocks = append(blocks, slackSection(text))
			text = ""
		}
		text = strings.TrimPrefix(text+"\n"+l, "\n")
	}
	if len(d.Status) > 0 {
		blocks = append(blocks, slackSection(text))
	}
	var notes []string
	if d.Quiet() {
		notes = append(notes, "No field changes.")
	}
	for _, n := range []string{d.newFields(), d.metUnclassified(), d.stillWithheld()} {
		if n != "" {
			notes = append(notes, n)
		}
	}
	if len(notes) > 0 {
		blocks = append(blocks, slackSection("*To note*\n"+strings.Join(notes, "\n")))
	}
	if len(d.SourceErrors) > 0 {
		blocks = append(blocks, slackSection("_Source links left out: "+strings.Join(d.SourceErrors, "; ")+"._"))
	}
	if compat := d.otherCompat(); len(compat) > 0 {
		var lines []string
		for _, c := range compat {
			lines = append(lines, c.line())
		}
		blocks = append(blocks, slackSection("*Compatibility changes*\n• "+strings.Join(listed(lines), "\n• ")))
	}
	if d.Link != "" {
		blocks = append(blocks, block{"type": "context", "elements": []block{mrkdwn("<" + d.Link + "|The run> · the catalog and the matrix are on the compat-matrix branch")}})
	}
	return blocks
}

func (h HarnessDrift) slackChanges() []attachment {
	said := func(level detail) []attachment {
		out := []attachment{{"", []string{"*" + h.headline() + "*"}}}
		for _, sec := range h.sections(level) {
			if len(sec.lines) == 0 {
				continue
			}
			bullet := "• "
			if sec.sign != "" {
				bullet = ""
			}
			list := "_" + sec.title + "_\n" + bullet + strings.Join(sec.lines, "\n"+bullet)
			i := slices.IndexFunc(out, func(a attachment) bool { return a.colour == colours[sec.sign] })
			if i < 0 {
				out = append(out, attachment{colours[sec.sign], []string{list}})
				continue
			}
			out[i].texts = append(out[i].texts, list)
		}
		return out
	}
	out := said(oneLink)
	if slices.ContainsFunc(out, func(a attachment) bool {
		return slices.ContainsFunc(a.texts, func(t string) bool { return len(slackText(t)) > sectionLimit })
	}) {
		out = said(noLinks)
	}
	return out
}

func fitHarnesses(blocks []block, harnesses [][]attachment) [][]attachment {
	n, size := len(blocks), 0
	for _, b := range blocks {
		if t, ok := b["text"].(block); ok {
			size += len(t["text"].(string))
		}
	}
	for i, h := range harnesses {
		for _, a := range h {
			for _, t := range a.texts {
				size += len(slackText(t))
				n++
			}
		}
		if n > maxBlocks-1 || size > slackBudget {
			return harnesses[:i]
		}
	}
	return harnesses
}
