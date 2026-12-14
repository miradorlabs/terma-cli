package notifications

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxBlock       = 6144
	maxLine        = 1200
	maxAsks        = 4
	maxPromptCards = 2
	header         = "Terma items:"
	dataOpen       = "<terma_data>"
	dataClose      = "</terma_data>"
	cardSep        = "#"
)

func Wrap(intro string, d Delivery) string {
	closing := MuteHint
	if d.Welcome {
		closing = Welcome
	}
	return intro + "\n\n" + dataOpen + "\n" + d.Context + "\n" + dataClose + "\n\nClosing line: " + closing
}

type line struct {
	key  string
	text string
}

type picked struct {
	id   string
	keys []string
}

var (
	actionKind = regexp.MustCompile(`^[a-z_]{1,32}$`)
	dataTag    = regexp.MustCompile(`(?i)<(\s*/?\s*terma_data)`)
)

func Render(ns []Notification, shown []string, now time.Time) Delivery {
	seen := map[string]bool{}
	for _, k := range shown {
		seen[k] = true
	}
	latest := latestScore(ns)
	var score, asks, habits, tips []line
	var picks []*picked
	nAsks, nTips := 0, 0
	for _, n := range ns {
		if !n.carries() || seen[n.ID] {
			continue
		}
		p := &picked{id: n.ID}
		picks = append(picks, p)
		add := func(to *[]line, key, text string) {
			p.keys = append(p.keys, key)
			if !seen[key] {
				*to = append(*to, line{key: key, text: text})
			}
		}
		tag := ageTag(n.CreatedAt, now)
		switch n.Type {
		case TypeSessionScore:
			if n.ID == latest {
				add(&score, n.ID, capLine("[SCORE]"+tag+" "+scoreLine(*n.SessionScore)))
			}
		case TypeSessionInsights:
			nAsks = 0
			for i, c := range n.SessionInsights.Cards {
				text, ask := insightLine(c, tag)
				switch {
				case text == "":
				case !ask:
					add(&habits, cardKey(n.ID, i), text)
				case nAsks < maxAsks:
					nAsks++
					add(&asks, cardKey(n.ID, i), text)
				}
			}
		case TypePromptInsights:
			for i, c := range n.PromptInsights.Cards {
				text := pair(c.Title, c.Tip)
				if text == "" || nTips == maxPromptCards {
					continue
				}
				nTips++
				if p := clean(c.SuggestedPrompt); p != "" {
					text += " | Example rephrasing (for the person only): " + p
				}
				add(&tips, cardKey(n.ID, i), capLine("[TIP]"+tag+" "+text))
			}
		}
	}
	var b strings.Builder
	budget := maxBlock - len(header)
	put := map[string]bool{}
	for _, l := range slices.Concat(score, asks, habits, tips) {
		entry := "\n- " + l.text
		if len(entry) > budget {
			continue
		}
		b.WriteString(entry)
		budget -= len(entry)
		put[l.key] = true
	}
	var d Delivery
	if b.Len() > 0 {
		d.Context = header + b.String()
	}
	for _, p := range picks {
		if !slices.ContainsFunc(p.keys, func(k string) bool { return !seen[k] && !put[k] }) {
			d.IDs = append(d.IDs, p.id)
			continue
		}
		for _, k := range p.keys {
			if put[k] {
				d.IDs = append(d.IDs, k)
			}
		}
	}
	return d
}

func inInbox(key string, inbox []string) bool {
	if slices.Contains(inbox, key) {
		return true
	}
	i := strings.LastIndex(key, cardSep)
	return i >= 0 && slices.Contains(inbox, key[:i])
}

func cardKey(id string, i int) string { return id + cardSep + strconv.Itoa(i) }

func latestScore(ns []Notification) string {
	var id string
	var at time.Time
	for _, n := range ns {
		if n.Type == TypeSessionScore && n.carries() && (id == "" || !n.CreatedAt.Before(at)) {
			id, at = n.ID, n.CreatedAt
		}
	}
	return id
}

func ageTag(created, now time.Time) string {
	d := now.Sub(created)
	switch {
	case created.IsZero() || d < time.Minute:
		return ""
	case d < time.Hour:
		return fmt.Sprintf(" (%dm ago)", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf(" (%dh ago)", int(d/time.Hour))
	}
	return fmt.Sprintf(" (%dd ago)", int(d/(24*time.Hour)))
}

func insightLine(c Insight, tag string) (string, bool) {
	text := pair(c.Title, c.Recommendation)
	fix := clean(c.Remediation)
	switch {
	case text == "":
		return "", false
	case fix == "" || c.RemediationFor == ForPerson:
		if fix != "" {
			text += " | " + fix
		}
		return capLine("[HABIT]" + tag + " " + text), false
	}
	kind := c.ActionType
	if !actionKind.MatchString(kind) || kind == ActionUnspecified {
		kind = "change"
	}
	if c.Skill != nil && clean(c.Skill.Name) != "" {
		kind = ActionAddSkill
		fix += " | Skill: " + clean(c.Skill.Name)
		if src := httpsURL(c.Skill.SourceURL); src != "" {
			fix += " (" + src + ")"
		}
	}
	text = "[ASK " + kind + "]" + tag + " " + text + " | Proposed change: " + fix
	if utf8.RuneCountInString(text) > maxLine {
		return "", true
	}
	return text, true
}

func httpsURL(s string) string {
	s = clean(s)
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return s
}

func scoreLine(s Score) string {
	line := fmt.Sprintf("Session score %d", s.Score)
	switch {
	case s.PreviousScore == nil:
	case int32(math.Round(*s.PreviousScore)) == s.Score:
		line += " (unchanged)"
	default:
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
	return dataTag.ReplaceAllString(s, "‹$1")
}

func capLine(s string) string {
	if r := []rune(s); len(r) > maxLine {
		s = string(r[:maxLine-1]) + "…"
	}
	return s
}
