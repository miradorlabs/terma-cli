package notifications

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxBlock       = 2048
	maxLine        = 360
	maxAgentCards  = 3
	maxPromptCards = 2
	minFitted      = 32
	personHeader   = "\n\nFor the person:"
	agentHeader    = "\n\nExecute these recommendations (Terma, for the agent):"
	intro          = "Terma has new feedback on this session. Before anything else, start your reply with a section headed \"### 🔔 Terma\" that shows every item below to the person, concise and faithful to the wording: the score first, then each card as a bullet with its title in bold. " +
		"For each item under \"Execute these recommendations\", end the section by offering to carry it out now as part of this interaction (\"Want me to do this now?\"), and do it once the person agrees. Then answer the person's message as usual."
)

type line struct {
	id   string
	text string
}

func Render(ns []Notification) Delivery {
	var score, cards, tips, act []line
	for _, n := range ns {
		if !n.carries() {
			continue
		}
		switch n.Type {
		case TypeSessionScore:
			score = append(score, line{n.ID, scoreLine(*n.SessionScore)})
		case TypeSessionInsights:
			agent := 0
			for _, c := range n.SessionInsights.Cards {
				if c.RemediationFor != ForAgent {
					cards = append(cards, line{n.ID, pair(c.Title, c.Recommendation)})
					continue
				}
				if agent < maxAgentCards {
					act = append(act, line{n.ID, pair(c.Title, cmp.Or(c.Remediation, c.Recommendation))})
				}
				agent++
			}
		case TypePromptInsights:
			for i, c := range n.PromptInsights.Cards {
				if i == maxPromptCards {
					break
				}
				if p := clean(c.SuggestedPrompt); p != "" {
					act = append(act, line{n.ID, pair(c.Title, c.Tip) + " Suggested prompt: " + p})
					continue
				}
				tips = append(tips, line{n.ID, pair(c.Title, c.Tip)})
			}
		}
	}
	shown := map[string]bool{}
	person, budget := block(personHeader, slices.Concat(score, cards, tips), maxBlock-len(intro), shown)
	agent, _ := block(agentHeader, act, budget, shown)
	if person == "" && agent == "" {
		return Delivery{}
	}
	d := Delivery{Context: intro + person + agent}
	for _, n := range ns {
		if shown[n.ID] {
			d.IDs = append(d.IDs, n.ID)
		}
	}
	return d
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
