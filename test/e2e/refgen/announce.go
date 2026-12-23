package main

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

type Announcement struct {
	failedRuns   []uint64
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
	Checks       int           `json:"checks"`
	Passed       int           `json:"passed"`
	Unlisted     []Sighting    `json:"unlisted_models,omitempty"`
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

func completeProfile(s *Snapshot) bool {
	return !s.Capture.Partial && !s.Capture.Truncated && hasProfileRequests(s)
}

func hasProfileRequests(s *Snapshot) bool {
	if len(s.Capture.Command) == 0 || len(s.Request) == 0 {
		return false
	}
	if agent := metaOf(s.Harness).secondAgent; agent != "" {
		turn, _ := s.Behavior[agent].(map[string]any)
		request, _ := turn["request"].(map[string]any)
		return len(request) > 0
	}
	return true
}

func inSuite(capability string) bool {
	return slices.ContainsFunc(e2e.Capabilities, func(c e2e.Capability) bool { return c.ID == capability })
}

func checked(s, previous *Snapshot) bool {
	if s.Support == nil || len(s.Support.Capabilities) == 0 {
		return false
	}
	switch s.Support.Status {
	case "supported", "degraded", "unsupported":
	default:
		return false
	}
	type check struct{ id, platform string }
	ran := map[check]bool{}
	for _, c := range s.Support.Capabilities {
		if c.Result != "pass" && c.Result != "fail" {
			return false
		}
		ran[check{c.ID, c.Platform}] = true
	}
	if agentOf(s.Harness) != s.Harness && agentVersion(s) == "" {
		return false
	}
	for _, id := range metaOf(s.Harness).requiredChecks {
		if !ran[check{id, s.Platform}] {
			return false
		}
	}
	if previous != nil && previous.Support != nil {
		for _, c := range previous.Support.Capabilities {
			if (c.Result == "pass" || c.Result == "fail") && inSuite(c.ID) && !ran[check{c.ID, c.Platform}] {
				return false
			}
		}
	}
	return true
}

func (n night) announce(site string, entry HarnessEntry, entries []VersionEntry, diffs map[string]*Diff, byVersion map[string]*Snapshot, before string,
	partialBefore func(version string) bool, silent bool) []Announcement {
	now := n.now
	if before == "" || site == "" {
		return nil
	}
	window, err := strconv.Atoi(os.Getenv("TERMA_REFERENCE_MAX"))
	if err != nil || window < 0 {
		window = 5
	}
	if metaOf(entry.ID).feed != "" {
		window = 1
	}
	var out []Announcement
	var lastProfile, lastVerified, told *Snapshot
	var seen seenModels
	for i := len(entries) - 1; i >= 0; i-- {
		if told != nil && !told.Capture.PendingPost {
			seen.add(told)
		}
		e := entries[i]
		s := byVersion[e.Version]
		told = s
		previous := lastProfile
		profile := completeProfile(s)
		verified := profile && checked(s, lastVerified)
		if profile {
			lastProfile = s
		}
		if verified {
			lastVerified = s
		}
		c := &s.Capture
		release := versionLess(before, e.Version)
		recovered := partialBefore(e.Version) && !c.Partial && c.AnnouncedAt != nil
		if !release && !recovered && !c.PendingPost {
			continue
		}
		waited := c.PendingPost
		c.PendingPost = false
		if !release && i >= window {
			continue
		}
		if previous == nil || !verified {
			c.PendingPost = i < window
			entries[i].NeedsChecks = c.PendingPost && profile && !verified
			continue
		}
		if silent && waited {
			c.PendingPost = true
			continue
		}
		d := diffs[previous.Version+".."+e.Version]
		if d == nil {
			d = refdiff.New(previous, s, nil, now)
		}
		a := Announcement{Harness: entry.ID, Name: entry.Name, Version: e.Version, Previous: previous.Version,
			Changes: d.Summary.Changes, Impact: ImpactN(d.Summary.Impact), Undocumented: d.Summary.Undocumented,
			Highlights: refdiff.Highlights(d, 5), Signing: e.Signing,
			URL: fmt.Sprintf("%s/h/%s/%s", site, entry.ID, e.Version), Support: e.Support, Failed: failedChecks(s),
			CompareURL: fmt.Sprintf("%s/harnesses/%s/compare/%s...%s", site, entry.ID, previous.Version, e.Version),
			Completed:  c.AnnouncedAt != nil, Unlisted: n.listed.sightings(s, seen)}
		a.Checks = len(s.Support.Capabilities)
		for _, check := range s.Support.Capabilities {
			if check.Result == "pass" {
				a.Passed++
			}
		}
		if !a.Completed {
			c.AnnouncedAt = &now
			a.Text = postText(a)
		}
		if len(a.Failed) > 0 {
			version := supportVersion(s)
			for _, row := range n.history {
				if row.Harness == s.Harness && row.Version == version && row.Result == "fail" && row.RunID != 0 && !slices.Contains(a.failedRuns, row.RunID) {
					a.failedRuns = append(a.failedRuns, row.RunID)
				}
			}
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
	var out []string
	for _, c := range s.Support.Capabilities {
		if c.Result != "fail" {
			continue
		}
		label := c.Label
		if label == "" {
			label = c.ID
		}
		if c.Platform != "" {
			osName, arch, _ := strings.Cut(c.Platform, "/")
			switch osName {
			case "darwin":
				osName = "macOS"
			case "linux":
				osName = "Linux"
			}
			label += " (" + strings.TrimSpace(osName+" "+arch) + ")"
		}
		if c.Why != "" {
			label += " — " + c.Why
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
		v += "\n• " + slackEscape(strings.Join(a.Failed, "\n• "))
	}
	if a.Checks > 0 {
		v += fmt.Sprintf("\n%d of %d compatibility checks passed", a.Passed, a.Checks)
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
	var points []string
	for _, s := range a.Unlisted {
		points = append(points, sightingLine(s))
	}
	for _, h := range append(points, a.Highlights...) {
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
	summary := fmt.Sprintf("*%s %s* is out", a.Name, a.Version)
	if a.Completed {
		summary = fmt.Sprintf("*%s %s* checks complete", a.Name, a.Version)
	}
	if a.Previous != "" {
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
	blocks := []SlackBlock{section(summary)}
	if len(a.Unlisted) > 0 {
		blocks = append(blocks, section(slackSightings(a.Unlisted)))
	}
	blocks = append(blocks, section(teamVerdict(a)))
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
	if repo := os.Getenv("GITHUB_REPOSITORY"); repo != "" {
		for i, id := range a.failedRuns {
			label := "View test run"
			if len(a.failedRuns) > 1 {
				label += fmt.Sprintf(" %d", i+1)
			}
			buttons = append(buttons, button(label, fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id)))
		}
	}
	blocks = append(blocks, SlackBlock{Type: "actions", Elements: buttons})
	title := fmt.Sprintf("%s %s is out", a.Name, a.Version)
	if a.Completed {
		title = fmt.Sprintf("%s %s checks complete", a.Name, a.Version)
	}
	if len(a.Unlisted) > 0 {
		ids := make([]string, len(a.Unlisted))
		for i, s := range a.Unlisted {
			ids[i] = s.ID
		}
		title += ", names unlisted " + strings.Join(ids, ", ")
	}
	return &SlackMessage{Text: fmt.Sprintf("%s (%s with terma): %s", title, verdictWord(a.Support), a.URL), Blocks: blocks}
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
