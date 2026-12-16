package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

type Announcement struct {
	Harness      string        `json:"harness"`
	Name         string        `json:"name"`
	Version      string        `json:"version"`
	Previous     string        `json:"previous,omitempty"`
	URL          string        `json:"url"`
	CompareURL   string        `json:"compare_url,omitempty"`
	Changes      int           `json:"changes"`
	Impact       ImpactN       `json:"impact"`
	Undocumented *int          `json:"undocumented"`
	Highlights   []string      `json:"highlights"`
	Signing      *string       `json:"signing"`
	Support      string        `json:"support"`
	Failed       []string      `json:"failed,omitempty"`
	Partial      bool          `json:"partial,omitempty"`
	Completed    bool          `json:"completed,omitempty"`
	FinalAttempt int           `json:"final_attempt,omitempty"`
	Text         string        `json:"text"`
	Slack        *SlackMessage `json:"slack"`
}

type SlackMessage struct {
	Blocks      []SlackBlock `json:"blocks"`
	Text        string       `json:"text"`
	UnfurlLinks bool         `json:"unfurl_links"`
}

type SlackBlock struct {
	Elements []SlackButton `json:"elements,omitempty"`
	Text     *SlackText    `json:"text,omitempty"`
	Type     string        `json:"type"`
}

type SlackButton struct {
	Text SlackText `json:"text"`
	Type string    `json:"type"`
	URL  string    `json:"url"`
}

type SlackText struct {
	Text string `json:"text"`
	Type string `json:"type"`
}

type ImpactN map[string]int

func newestPublished(byVersion map[string]*Snapshot) string {
	newest := ""
	for v := range byVersion {
		if newest == "" || versionLess(newest, v) {
			newest = v
		}
	}
	return newest
}

func referenceLimit(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n >= 0 {
		return n
	}
	return fallback
}

func announce(site string, entry HarnessEntry, entries []VersionEntry, diffs map[string]*Diff, byVersion map[string]*Snapshot, before string,
	partialBefore func(version string) bool, now time.Time) []Announcement {
	if before == "" || site == "" {
		return nil
	}
	maxAttempts := referenceLimit("TERMA_REFERENCE_MAX_ATTEMPTS", 4)
	window := referenceLimit("TERMA_REFERENCE_MAX", 5)
	if metaOf(entry.ID).feed != "" {
		window = 1
	}
	var out []Announcement
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		s := byVersion[e.Version]
		c := &s.Capture
		release := versionLess(before, e.Version) || c.PendingPost
		completed := !release && partialBefore(e.Version) && !c.Partial && c.AnnouncedAt != nil
		if !release && !completed {
			continue
		}
		if release {
			c.PendingPost = false
			if c.Partial && e.Support == "untested" {
				if i >= window {
					continue
				}
				if c.Attempts < maxAttempts {
					c.PendingPost = true
					continue
				}
			}
			c.AnnouncedAt = &now
		}
		a := Announcement{Harness: entry.ID, Name: entry.Name, Version: e.Version, Changes: e.Changes, Impact: ImpactN(e.Impact),
			Undocumented: e.Undocumented, Highlights: []string{}, Signing: e.Signing,
			URL: fmt.Sprintf("%s/h/%s/%s", site, entry.ID, e.Version), Support: e.Support, Failed: failedChecks(s), Partial: s.Capture.Partial,
			Completed: completed}
		if c.Partial && c.Attempts >= maxAttempts {
			a.FinalAttempt = c.Attempts
		}
		if e.Previous != nil {
			a.Previous = *e.Previous
			a.CompareURL = fmt.Sprintf("%s/harnesses/%s/compare/%s...%s", site, entry.ID, *e.Previous, e.Version)
			if d := diffs[*e.Previous+".."+e.Version]; d != nil {
				a.Highlights = refdiff.Highlights(d, 5)
			}
		}
		if !completed {
			a.Text = postText(a)
		}
		a.Slack = slackMessage(a)
		out = append(out, a)
	}
	return out
}

func failedChecks(s *Snapshot) []string {
	if s.Support == nil {
		return nil
	}
	failed, ran := map[string][]string{}, map[string]int{}
	var order []string
	for _, c := range s.Support.Capabilities {
		label := c.Label
		if label == "" {
			label = c.ID
		}
		ran[label]++
		if c.Result != "fail" {
			continue
		}
		if failed[label] == nil {
			order = append(order, label)
		}
		failed[label] = append(failed[label], c.Platform)
	}
	out := make([]string, 0, len(order))
	for _, label := range order {
		if len(failed[label]) < ran[label] {
			label += " (" + strings.Join(failed[label], ", ") + ")"
		}
		out = append(out, label)
	}
	return out
}

func teamVerdict(a Announcement) string {
	var v string
	switch a.Support {
	case "supported":
		v = ":white_check_mark: *Works with terma*"
	case "degraded":
		v = ":warning: *Partly broken with terma*"
	case "unsupported":
		v = ":x: *Broken with terma*"
	default:
		v = ":grey_question: *Not tested with terma*"
	}
	if len(a.Failed) > 0 {
		v += ": " + slackEscape(strings.Join(a.Failed, "; "))
	}
	if n := a.FinalAttempt; n > 0 {
		v += fmt.Sprintf("\nCapture incomplete after %d %s. Automatic retries have stopped.", n, plural(n, "attempt", "attempts"))
	} else if a.Partial {
		v += "\n:hourglass: Capture incomplete. It will be tried again in a few hours."
	}
	return v
}

func postText(a Announcement) string {
	const limit, link = 280, 23
	head := fmt.Sprintf("%s %s is out.", a.Name, a.Version)
	if a.Previous != "" && a.Changes > 0 {
		head += fmt.Sprintf(" %d %s since %s", a.Changes, plural(a.Changes, "change", "changes"), a.Previous)
		if a.Undocumented != nil && *a.Undocumented > 0 {
			head += fmt.Sprintf(", %d not in the changelog", *a.Undocumented)
		}
		head += ":"
	}
	text := head
	room := limit - link - 1
	for _, h := range a.Highlights {
		next := text + "\n· " + h
		if utf8.RuneCountInString(next) > room {
			break
		}
		text = next
	}
	return text + "\n" + a.URL
}

func slackMessage(a Announcement) *SlackMessage {
	section := func(text string) SlackBlock {
		return SlackBlock{Type: "section", Text: &SlackText{Type: "mrkdwn", Text: text}}
	}
	button := func(label, url string) SlackButton {
		return SlackButton{Type: "button", Text: SlackText{Type: "plain_text", Text: label}, URL: url}
	}
	if a.Completed {
		return &SlackMessage{Text: fmt.Sprintf("%s %s is captured whole now (%s with terma): %s", a.Name, a.Version, verdictWord(a.Support), a.URL),
			Blocks: []SlackBlock{section(fmt.Sprintf("*%s %s* is captured whole now", a.Name, a.Version)), section(teamVerdict(a)),
				{Type: "actions", Elements: []SlackButton{button("View changelog", a.URL)}}}}
	}
	summary := fmt.Sprintf("*%s %s* is out", a.Name, a.Version)
	if a.Previous != "" && a.Changes > 0 {
		summary += fmt.Sprintf(": %d %s since %s", a.Changes, plural(a.Changes, "change", "changes"), a.Previous)
	}
	var counts []string
	for _, k := range []string{"breaking", "degrading", "notable"} {
		if n := a.Impact[k]; n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", n, k))
		}
	}
	if a.Undocumented != nil && *a.Undocumented > 0 {
		counts = append(counts, fmt.Sprintf("%d not in the vendor's changelog", *a.Undocumented))
	}
	if a.Signing != nil && *a.Signing != "valid" {
		counts = append(counts, "code signature "+*a.Signing)
	}
	if len(counts) > 0 {
		summary += "\n" + strings.Join(counts, " · ")
	}
	blocks := []SlackBlock{section(summary), section(teamVerdict(a))}
	if len(a.Highlights) > 0 {
		var sb strings.Builder
		for _, h := range a.Highlights {
			sb.WriteString("• " + slackEscape(h) + "\n")
		}
		blocks = append(blocks, section(strings.TrimSpace(sb.String())))
	}
	buttons := []SlackButton{button("View changelog", a.URL)}
	if a.CompareURL != "" {
		buttons = append(buttons, button("Compare with "+a.Previous, a.CompareURL))
	}
	blocks = append(blocks, SlackBlock{Type: "actions", Elements: buttons})
	return &SlackMessage{Text: fmt.Sprintf("%s %s is out (%s with terma): %s", a.Name, a.Version, verdictWord(a.Support), a.URL), Blocks: blocks}
}

func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func verdictWord(support string) string {
	switch support {
	case "supported":
		return "works"
	case "degraded":
		return "partly broken"
	case "unsupported":
		return "broken"
	}
	return "not tested"
}
