package main

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e"
)

const (
	maxHeldReasons     = 5
	defaultMaxAttempts = 4
)

type Held struct {
	Attempts     int      `json:"attempts"`
	Reasons      []string `json:"reasons"`
	Builds       string   `json:"builds"`
	ReleasesLeft int      `json:"releases_left"`
}

func (n night) held(site string, entry HarnessEntry, entries []VersionEntry, releasesLeft int, s, previous, lastVerified *Snapshot) (Announcement, bool) {
	e := entries[0]
	waitsOn, builds := entries[:1], e.Version
	if completeProfile(s) && !e.NeedsChecks {
		waitsOn = entries[:min(releasesLeft, len(entries))]
	}
	if previous == nil && len(entries) > 1 {
		builds = entries[1].Version + "," + builds
	}
	tried := func(e VersionEntry) bool { return slices.Contains(n.attempted, buildID{entry.ID, e.Version}) }
	if s.Capture.AnnouncedAt != nil || !slices.ContainsFunc(waitsOn, tried) || slices.ContainsFunc(waitsOn, retryComing) {
		return Announcement{}, false
	}
	a := Announcement{Harness: entry.ID, Name: entry.Name, Version: e.Version, URL: fmt.Sprintf("%s/h/%s/%s", site, entry.ID, e.Version), Support: e.Support,
		Held: &Held{Attempts: s.Capture.Attempts, Reasons: heldReasons(s, previous, lastVerified), Builds: entry.ID + "=" + builds, ReleasesLeft: releasesLeft}}
	a.Slack = heldMessage(a)
	return a, true
}

func retryComing(e VersionEntry) bool {
	limit, err := strconv.Atoi(os.Getenv("TERMA_REFERENCE_MAX_ATTEMPTS"))
	if err != nil {
		limit = defaultMaxAttempts
	}
	return (e.Partial || e.NeedsChecks) && e.Attempts < limit
}

func heldReasons(s, previous, lastVerified *Snapshot) []string {
	var out []string
	switch {
	case slices.Contains(s.Capture.Notes, unfinishedNote):
		out = append(out, "part of its capture did not finish")
	case s.Capture.Partial || s.Capture.Truncated:
		out = append(out, "its capture failed")
	case !hasProfileRequests(s):
		out = append(out, "its first turn sent no complete model request")
	}
	out = append(out, missingChecks(s, lastVerified)...)
	if previous == nil {
		out = append(out, "no earlier complete release to compare it with")
	}
	if more := len(out) - maxHeldReasons; more > 0 {
		out = append(out[:maxHeldReasons], fmt.Sprintf("and %d more", more))
	}
	return out
}

func missingChecks(s, previous *Snapshot) []string {
	if s.Support == nil || len(s.Support.Capabilities) == 0 {
		return []string{"no compatibility check ran"}
	}
	var out []string
	switch s.Support.Status {
	case "supported", "degraded", "unsupported":
	default:
		out = append(out, "its checks gave no verdict")
	}
	type check struct{ id, platform string }
	ran := map[check]bool{}
	for _, c := range s.Support.Capabilities {
		ran[check{c.ID, c.Platform}] = true
		if !ranToAnEnd(c.Result) {
			out = append(out, "not run: "+checkLabel(c.ID, c.Label, c.Platform))
		}
	}
	missing := func(id, label, platform string) {
		c := check{id, platform}
		if !ran[c] {
			ran[c] = true
			out = append(out, "not run: "+checkLabel(id, label, platform))
		}
	}
	if agentOf(s.Harness) != s.Harness && agentVersion(s) == "" {
		out = append(out, "the version of its agent is not known")
	}
	for _, id := range metaOf(s.Harness).requiredChecks {
		missing(id, "", s.Platform)
	}
	if previous != nil && previous.Support != nil {
		for _, c := range previous.Support.Capabilities {
			if ranToAnEnd(c.Result) && inSuite(c.ID) {
				missing(c.ID, c.Label, c.Platform)
			}
		}
	}
	return out
}

func ranToAnEnd(result string) bool { return result == "pass" || result == "fail" }

func checkLabel(id, label, platform string) string {
	if label == "" {
		label = id
		if i := slices.IndexFunc(e2e.Capabilities, func(c e2e.Capability) bool { return c.ID == id }); i >= 0 {
			label = e2e.Capabilities[i].Label
		}
	}
	if platform == "" {
		return label
	}
	osName, arch, _ := strings.Cut(platform, "/")
	switch osName {
	case "darwin":
		osName = "macOS"
	case "linux":
		osName = "Linux"
	}
	return label + " (" + strings.TrimSpace(osName+" "+arch) + ")"
}

func heldMessage(a Announcement) *SlackMessage {
	h := a.Held
	head := fmt.Sprintf("was not announced after %d %s, and no more are coming", h.Attempts, plural(h.Attempts, "try", "tries"))
	left := "the next release is"
	if h.ReleasesLeft > 1 {
		left = fmt.Sprintf("%d more releases are", h.ReleasesLeft)
	}
	blocks := []SlackBlock{
		slackSection(fmt.Sprintf(":warning: *%s %s* %s\n• %s", a.Name, a.Version, head, slackEscape(strings.Join(h.Reasons, "\n• ")))),
		slackSection(fmt.Sprintf("To try again, run the workflow by hand with `%s`. It can still be posted until %s out.", h.Builds, left)),
	}
	if repo := os.Getenv("GITHUB_REPOSITORY"); repo != "" {
		actions := "https://github.com/" + repo + "/actions/"
		buttons := []SlackButton{slackButton("Run by hand", actions+"workflows/reference.yml")}
		if id := os.Getenv("GITHUB_RUN_ID"); id != "" {
			buttons = append(buttons, slackButton("View last try", actions+"runs/"+id))
		}
		blocks = append(blocks, SlackBlock{Type: "actions", Elements: buttons})
	}
	return &SlackMessage{Text: fmt.Sprintf("%s %s %s", a.Name, a.Version, head), Blocks: blocks}
}
