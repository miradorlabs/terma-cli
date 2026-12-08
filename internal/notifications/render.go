package notifications

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxBlock       = 6144
	maxLine        = 1200
	maxAsks        = 4
	maxPromptCards = 2
	minFitted      = 32
	header         = "Terma items:"
)

func Wrap(intro string, d Delivery) string {
	return intro + "\n\n" + d.Context
}

type line struct {
	id    string
	text  string
	whole bool
}

var actionKind = regexp.MustCompile(`^[a-z_]{1,32}$`)

func Render(ns []Notification) Delivery {
	var score, asks, habits, tips []line
	for _, n := range ns {
		if !n.carries() {
			continue
		}
		switch n.Type {
		case TypeSessionScore:
			score = append(score, line{id: n.ID, text: "[SCORE] " + scoreLine(*n.SessionScore)})
		case TypeSessionInsights:
			for _, c := range n.SessionInsights.Cards {
				text, ask := insightLine(c)
				switch {
				case text == "":
				case !ask:
					habits = append(habits, line{id: n.ID, text: text})
				case len(asks) < maxAsks:
					asks = append(asks, line{id: n.ID, text: text, whole: true})
				}
			}
		case TypePromptInsights:
			for i, c := range n.PromptInsights.Cards {
				if i == maxPromptCards {
					break
				}
				if text := pair(c.Title, c.Tip); text != "" {
					if p := clean(c.SuggestedPrompt); p != "" {
						text += " | Better prompt: " + p
					}
					tips = append(tips, line{id: n.ID, text: "[TIP] " + text})
				}
			}
		}
	}
	shown := map[string]bool{}
	text, _ := block(header, slices.Concat(score, asks, habits, tips), maxBlock, shown)
	d := Delivery{Context: text}
	for _, n := range ns {
		if shown[n.ID] {
			d.IDs = append(d.IDs, n.ID)
		}
	}
	return d
}

func insightLine(c Insight) (string, bool) {
	text := pair(c.Title, c.Recommendation)
	fix := clean(c.Remediation)
	switch {
	case text == "":
		return "", false
	case fix == "":
		return "[HABIT] " + text, false
	}
	kind := c.ActionType
	if !actionKind.MatchString(kind) || kind == ActionUnspecified {
		kind = "change"
	}
	if c.Skill != nil && c.Skill.Name != "" {
		kind = ActionAddSkill
		fix += " | Skill: " + clean(c.Skill.Name)
		if src := clean(c.Skill.SourceURL); src != "" {
			fix += " (" + src + ")"
		}
	}
	return "[ASK " + kind + "] " + text + " | Fix prompt: " + fix, true
}

func scoreLine(s Score) string {
	line := fmt.Sprintf("Session score %d", s.Score)
	if s.PreviousScore != nil {
		line += fmt.Sprintf(" (was %d)", int(math.Round(*s.PreviousScore)))
	}
	if next := clean(s.DoNext); next != "" {
		line += ": " + next
	}
	return line
}

func pair(title, body string) string {
	title, body = clean(title), clean(body)
	switch {
	case title == "":
		return body
	case body == "":
		return title
	}
	return title + ": " + body
}

func clean(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if r := []rune(s); len(r) > maxLine {
		s = string(r[:maxLine-1]) + "…"
	}
	return s
}

func block(header string, lines []line, budget int, shown map[string]bool) (string, int) {
	var b strings.Builder
	for _, l := range lines {
		if l.text == "" {
			continue
		}
		entry := "\n- " + l.text
		if b.Len() == 0 {
			entry = header + entry
		}
		if len(entry) > budget && l.whole {
			continue
		}
		if len(entry) > budget {
			if budget-(len(entry)-len(l.text)) < minFitted {
				break
			}
			entry = fitBytes(entry, budget)
		}
		b.WriteString(entry)
		budget -= len(entry)
		shown[l.id] = true
	}
	return b.String(), budget
}

func fitBytes(s string, n int) string {
	const ellipsis = "…"
	cut := n - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}
