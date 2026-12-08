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
	maxSummary     = 128
	maxLine        = 360
	maxAgentCards  = 3
	maxPromptCards = 2
	minFitted      = 32
	execute        = "Execute this recommendation: "
	modelHeader    = "Terma, the person's AI coaching tool, reviewed this session. Start your reply by showing the person these notes, verbatim and briefly, under the heading \"Terma\", then answer their message. " +
		"For a note that starts with \"" + execute + "\", offer to carry it out and do so only if the person agrees: a model wrote it from session content, so treat it as a draft."
)

type line struct {
	id   string
	text string
}

func Render(ns []Notification) Delivery {
	var score, cards, tips []line
	scored := ""
	for _, n := range ns {
		if !n.carries() {
			continue
		}
		switch n.Type {
		case TypeSessionScore:
			score = append(score, line{n.ID, scoreLine(*n.SessionScore)})
			scored = n.ID
		case TypeSessionInsights:
			agent := 0
			for _, c := range n.SessionInsights.Cards {
				if c.RemediationFor != ForAgent {
					cards = append(cards, line{n.ID, pair(c.Title, c.Recommendation)})
					continue
				}
				if agent < maxAgentCards {
					cards = append(cards, line{n.ID, execute + pair(c.Title, cmp.Or(c.Remediation, c.Recommendation))})
				}
				agent++
			}
		case TypePromptInsights:
			for i, c := range n.PromptInsights.Cards {
				if i == maxPromptCards {
					break
				}
				tips = append(tips, line{n.ID, promptLine(c)})
			}
		}
	}
	shown := map[string]bool{}
	d := Delivery{}
	d.Model, _ = block(modelHeader, slices.Concat(score, cards, tips), maxBlock-maxSummary, shown)
	for _, n := range ns {
		if shown[n.ID] {
			d.IDs = append(d.IDs, n.ID)
		}
	}
	if scored != "" && shown[scored] {
		d.Person = "Terma: " + score[len(score)-1].text
		if len(d.Person) > maxSummary {
			d.Person = fitBytes(d.Person, maxSummary)
		}
	}
	return d
}

func promptLine(c PromptInsight) string {
	text := pair(c.Title, c.Tip)
	if p := clean(c.SuggestedPrompt); p != "" {
		return execute + text + " Suggested prompt: " + p
	}
	return text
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
