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
	maxBlock       = 6144
	maxLine        = 1200
	maxAgentCards  = 3
	maxPromptCards = 2
	minFitted      = 32
	header         = "Terma items:"
)

const introBefore = `Terma has new feedback on this session. Handle it before answering the person's message:
1. Start your reply with a section headed "### 🔔 Terma". Show the [SCORE] line first (score, previous score, what to do next), then every other item as a bullet with its title in bold, saying what kind it is: a prompt suggestion, a skill, an agent change, a habit or a tip. Keep the wording faithful and short.
2. `

const introAfter = `
3. For each item the person chooses to apply, do it now: [ASK prompt] means run the suggested prompt as the next task; [ASK skill] means install or load that skill from its source and use it; any other [ASK ...] means make the change described after "Apply:" (for a rule, show the exact text and where it goes before writing it).
4. [HABIT] and [TIP] items are for the person only: show them, and never act on them.
Then answer the person's message.`

const AskInReply = `For every [ASK ...] item, end the section by asking the person, as a numbered list, which ones to apply ("Terma suggests: <title>. Apply it now?"), and wait for their answer before acting on any of them.`

func Wrap(ask string, d Delivery) string {
	return introBefore + ask + introAfter + "\n\n" + d.Context
}

type line struct {
	id   string
	text string
}

func Render(ns []Notification) Delivery {
	var score, asks, habits, tips []line
	for _, n := range ns {
		if !n.carries() {
			continue
		}
		switch n.Type {
		case TypeSessionScore:
			score = append(score, line{n.ID, "[SCORE] " + scoreLine(*n.SessionScore)})
		case TypeSessionInsights:
			agent := 0
			for _, c := range n.SessionInsights.Cards {
				text, ask := insightLine(c)
				switch {
				case text == "":
				case !ask:
					habits = append(habits, line{n.ID, text})
				case agent < maxAgentCards:
					asks = append(asks, line{n.ID, text})
					agent++
				}
			}
		case TypePromptInsights:
			for i, c := range n.PromptInsights.Cards {
				if i == maxPromptCards {
					break
				}
				if text := pair(c.Title, c.Tip); text != "" {
					if p := clean(c.SuggestedPrompt); p != "" {
						asks = append(asks, line{n.ID, "[ASK prompt] " + text + " | Suggested prompt: " + p})
						continue
					}
					tips = append(tips, line{n.ID, "[TIP] " + text})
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
	if text == "" {
		return "", false
	}
	apply := " | Apply: " + cmp.Or(clean(c.Remediation), clean(c.Recommendation))
	switch {
	case c.Skill != nil && c.Skill.Name != "" || c.ActionType == ActionAddSkill:
		skill := ""
		if c.Skill != nil && c.Skill.Name != "" {
			skill = " | Skill: " + clean(c.Skill.Name)
			if src := clean(c.Skill.SourceURL); src != "" {
				skill += " (" + src + ")"
			}
		}
		return "[ASK skill] " + text + skill + apply, true
	case c.RemediationFor == ForAgent:
		kind := c.ActionType
		if kind == "" || kind == ActionUnspecified {
			kind = "change"
		}
		return "[ASK " + clean(kind) + "] " + text + apply, true
	}
	return "[HABIT] " + text, false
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
