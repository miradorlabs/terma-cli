package main

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

type Announcement struct {
	Model       string        `json:"model"`
	Vendor      string        `json:"vendor"`
	Name        string        `json:"name"`
	URL         string        `json:"url"`
	Predecessor *string       `json:"predecessor"`
	Facts       []string      `json:"facts"`
	Highlights  []string      `json:"highlights"`
	Accepted    int           `json:"accepted"`
	Rejected    int           `json:"rejected"`
	Text        string        `json:"text"`
	Slack       *SlackMessage `json:"slack"`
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

func announcements(res *result, site, since string, state *probeState) []Announcement {
	out := []Announcement{}
	pending := map[string]bool{}
	for _, id := range state.Pending {
		pending[id] = true
	}
	state.Pending = nil
	for _, id := range res.new {
		s := res.snaps[id]
		released, _ := s.Facts[factReleasedAt].(string)
		recentRelease := since != "" && released != "" && released >= since[:min(len(since), len(released))]
		if res.vendored[s.Vendor] || recentRelease {
			pending[id] = true
		}
	}
	for _, id := range sortedKeys(pending) {
		s := res.snaps[id]
		if s == nil || !s.Listed || s.Facts[factStatus] == "retired" {
			continue
		}
		n := res.notes[id]
		context, _ := s.Facts[factContextWindow].(int64)
		output, _ := s.Facts[factMaxOutput].(int64)
		v := vendorByID(s.Vendor)
		needsProbe := v != nil && v.probe != nil
		if site == "" || n == nil || n.ID != id || context <= 0 || output <= 0 ||
			needsProbe && (s.API == nil || s.API.Probes == nil || !s.API.Probes.complete) {
			state.Pending = append(state.Pending, id)
			continue
		}
		a := Announcement{Model: id, Vendor: s.Vendor, Name: s.Name, URL: fmt.Sprintf("%s/m/%s", site, id),
			Facts: headline(s)}
		a.Predecessor = n.Predecessor
		a.Highlights = append(append([]string{}, n.VendorHighlights...), n.Highlights...)
		if s.API != nil && s.API.Probes != nil {
			for name, check := range s.API.Probes.Params {
				if name == "baseline" {
					continue
				}
				if check.Accepted {
					a.Accepted++
				} else {
					a.Rejected++
				}
			}
		}
		a.Text = postText(a, res.snaps)
		a.Slack = slackMessage(a, res.snaps)
		out = append(out, a)
	}
	return out
}

func headline(s *Snapshot) []string {
	var out []string
	if n, ok := s.Facts[factContextWindow].(int64); ok {
		out = append(out, tokens(n)+" context")
	}
	if n, ok := s.Facts[factMaxOutput].(int64); ok {
		out = append(out, tokens(n)+" output")
	}
	if d, ok := s.Facts[factKnowledgeCutoff].(string); ok {
		out = append(out, "knowledge to "+monthYear(d))
	}
	if e, ok := s.Facts[factReasoningEfforts].([]string); ok && len(e) > 0 {
		out = append(out, "effort "+strings.Join(e, "/"))
	}
	return out
}

func monthYear(d string) string {
	var y, m int
	if _, err := fmt.Sscanf(d, "%d-%d", &y, &m); err != nil || m < 1 || m > 12 {
		return d
	}
	return fmt.Sprintf("%s %d", [...]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}[m-1], y)
}

func vendorName(id string) string {
	if v := vendorByID(id); v != nil {
		return v.name
	}
	return id
}

func postText(a Announcement, snaps map[string]*Snapshot) string {
	const limit, link = 280, 23
	text := a.Name + " is out"
	if len(a.Facts) > 0 {
		text += ": " + strings.Join(a.Facts[:min(2, len(a.Facts))], ", ")
	}
	text += "."
	room := limit - link - 1
	if len(a.Highlights) > 0 {
		head := text + "\n" + newsHead(a, snaps)
		if utf8.RuneCountInString(head) < room {
			text = head
			for _, h := range a.Highlights {
				next := text + "\n· " + h
				if utf8.RuneCountInString(next) > room {
					break
				}
				text = next
			}
			if strings.HasSuffix(text, ":") {
				text = strings.TrimSuffix(text, "\n"+newsHead(a, snaps))
			}
		}
	}
	return text + "\n" + a.URL
}

func nameOf(id string, snaps map[string]*Snapshot) string {
	if s := snaps[id]; s != nil {
		return s.Name
	}
	return id
}

func slackMessage(a Announcement, snaps map[string]*Snapshot) *SlackMessage {
	summary := fmt.Sprintf("*%s* is out (%s)", slackEscape(a.Name), vendorName(a.Vendor))
	if len(a.Facts) > 0 {
		summary += ": " + slackEscape(strings.Join(a.Facts, " · "))
	}
	if a.Accepted+a.Rejected > 0 {
		summary += fmt.Sprintf("\nAPI parameter checks · %d accepted · %d rejected", a.Accepted, a.Rejected)
	}
	blocks := []SlackBlock{{Type: "section", Text: &SlackText{Type: "mrkdwn", Text: summary}}}
	if len(a.Highlights) > 0 {
		lines := []string{slackEscape(newsHead(a, snaps))}
		for _, h := range a.Highlights {
			lines = append(lines, "• "+slackEscape(h))
		}
		blocks = append(blocks, SlackBlock{Type: "section", Text: &SlackText{Type: "mrkdwn", Text: strings.Join(lines, "\n")}})
	}
	blocks = append(blocks, SlackBlock{Type: "actions", Elements: []SlackButton{
		{Type: "button", Text: SlackText{Type: "plain_text", Text: "View the notes"}, URL: a.URL}}})
	return &SlackMessage{Blocks: blocks, Text: fmt.Sprintf("%s is out: %s", a.Name, a.URL)}
}

func newsHead(a Announcement, snaps map[string]*Snapshot) string {
	if a.Predecessor != nil {
		return "New since " + nameOf(*a.Predecessor, snaps) + ":"
	}
	return "What's new:"
}

func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
