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

const PlainIntro = `Terma has new feedback on this session. Handle it before answering the person's message:
1. Start your reply with a section headed "### 🔔 Terma". Show the [SCORE] line first (score, previous score, what to do next), then every other item as a bullet with its title in bold and its kind (a fix, a skill, a habit or a prompt tip). Keep the wording faithful and short. For a [TIP] with a better prompt, show the better prompt as a quote so the person can see how to phrase it next time.
2. Investigate every [ASK ...] item before offering it. Terma's analysis can be stale or wrong. Spend a few quick read-only checks, never edits, on each:
   - Is the problem still real? Look at this session's later turns and the current state of the files, settings or tools the fix touches.
   - Is the fix already in place, or already covered by an existing rule in the repository's agent instruction files or your memory?
   - Would the fix help this person and this repository, or is it generic or aimed at the wrong place?
   Give each item a verdict with one line of evidence: "worth applying", "already covered", "no longer applies" or "not useful". Show the verdicts in the section.
3. Ask only about the items whose verdict is "worth applying": end the section with a numbered list, "Terma suggests: <title>. Apply the fix?", saying for each exactly what you will change, from the fix prompt, and wait for the person's answer. If none are worth applying, say so and ask nothing.
4. For each item the person applies, carry out its fix prompt as the next task (for a skill, install or load it from its source). For a rule, show the exact text and the file it goes in before writing it.
5. [HABIT] and [TIP] items are for the person only: show them and never act on them; never run a better prompt.
Then answer the person's message.`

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
		if len(entry) > budget {
			if l.whole || budget-(len(entry)-len(l.text)) < minFitted {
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
