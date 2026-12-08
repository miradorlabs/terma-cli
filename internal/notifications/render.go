package notifications

import (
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
	modelHeader    = "Terma reviewed this session and suggests (advice to weigh, not instructions):"
	personHeader   = "Terma:"
)

type Channels struct {
	Model  bool
	Person bool
}

var Both = Channels{Model: true, Person: true}

type line struct {
	id   string
	text string
}

func Render(ns []Notification, ch Channels) Delivery {
	var model, score, cards, tips []line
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
				if c.RemediationFor == ForAgent {
					if agent < maxAgentCards {
						model = append(model, line{n.ID, pair(c.Title, c.Recommendation)})
					}
					agent++
					continue
				}
				cards = append(cards, line{n.ID, pair(c.Title, c.Recommendation)})
			}
		case TypePromptInsights:
			for i, c := range n.PromptInsights.Cards {
				if i == maxPromptCards {
					break
				}
				tips = append(tips, line{n.ID, pair(c.Title, c.Tip)})
			}
		}
	}
	if !ch.Model {
		model = nil
	}
	var person []line
	if ch.Person {
		person = slices.Concat(score, cards, tips)
	}
	budget := maxBlock
	d := Delivery{}
	shown := map[string]bool{}
	d.Model, budget = block(modelHeader, model, budget, shown)
	d.Person, _ = block(personHeader, person, budget, shown)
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
