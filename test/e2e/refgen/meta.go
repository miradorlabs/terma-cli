package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

type harnessMeta struct {
	name, vendor, homepage string
	npm                    string
	npmNext                string
	githubReleases         string
	repo, language, tag    string
	changelog              string
	changelogRaw           string
	feed                   string
	secondAgent            string
	requiredChecks         []string
}

var harnesses = map[string]harnessMeta{
	"claude": {name: "Claude Code", vendor: "Anthropic", homepage: "https://claude.com/claude-code", npm: "@anthropic-ai/claude-code",
		changelog:    "https://github.com/anthropics/claude-code/blob/main/CHANGELOG.md",
		changelogRaw: "https://raw.githubusercontent.com/anthropics/claude-code/main/CHANGELOG.md"},
	"claude-desktop": {name: "Claude Desktop (Code)", vendor: "Anthropic", homepage: "https://claude.ai/download", feed: "claude-desktop", requiredChecks: []string{"relay.desktop"}},
	"codex": {name: "Codex CLI", vendor: "OpenAI", homepage: "https://github.com/openai/codex", npm: "@openai/codex",
		repo: "openai/codex", language: "rust", tag: "rust-v%s", changelog: "https://github.com/openai/codex/releases"},
	"codex-desktop": {name: "Codex app", vendor: "OpenAI", homepage: "https://openai.com/codex", feed: "codex-desktop", requiredChecks: []string{"relay.desktop", "relay.resumed_elsewhere"}},
	"gemini": {name: "Gemini CLI", vendor: "Google", homepage: "https://github.com/google-gemini/gemini-cli",
		repo: "google-gemini/gemini-cli", language: "typescript", changelog: "https://github.com/google-gemini/gemini-cli/releases"},
	"antigravity": {name: "Antigravity CLI", vendor: "Google", homepage: "https://antigravity.google/product/antigravity-cli",
		githubReleases: "google-antigravity/antigravity-cli",
		changelog:      "https://github.com/google-antigravity/antigravity-cli/blob/main/CHANGELOG.md",
		changelogRaw:   "https://raw.githubusercontent.com/google-antigravity/antigravity-cli/main/CHANGELOG.md",
		requiredChecks: []string{"relay.telemetry"}},
	"opencode": {name: "OpenCode", vendor: "Anomaly", homepage: "https://opencode.ai", npm: "opencode-ai", npmNext: "@opencode/cli",
		repo: "anomalyco/opencode", language: "typescript", tag: "v%s", changelog: "https://github.com/anomalyco/opencode/releases"},
	"pi": {name: "Pi", vendor: "Earendil", homepage: "https://github.com/earendil-works/pi", npm: "@earendil-works/pi-coding-agent",
		repo: "earendil-works/pi", language: "typescript", tag: "v%s", changelog: "https://github.com/earendil-works/pi/releases"},
	"omp": {name: "OMP", vendor: "can1357", homepage: "https://github.com/can1357/oh-my-pi", npm: "@oh-my-pi/pi-coding-agent",
		repo: "can1357/oh-my-pi", language: "typescript", tag: "v%s", changelog: "https://github.com/can1357/oh-my-pi/releases"},
	"grok": {name: "Grok Build", vendor: "xAI", homepage: "https://www.npmjs.com/package/@xai-official/grok", npm: "@xai-official/grok"},
	"hermes": {name: "Hermes Agent", vendor: "Nous Research", homepage: "https://github.com/NousResearch/hermes-agent",
		repo: "NousResearch/hermes-agent", language: "python", tag: "v%s", changelog: "https://github.com/NousResearch/hermes-agent/releases"},
	"dsh": {name: "DeepSeek Harness", vendor: "DeepSeek", homepage: "https://github.com/deepseek-ai/deepseek-harness", npm: "@deepseek-ai/dsh",
		repo: "deepseek-ai/deepseek-harness", language: "typescript", tag: "dsh-v%s", changelog: "https://github.com/deepseek-ai/deepseek-harness/releases"},
	"copilot": {name: "GitHub Copilot CLI", vendor: "GitHub", homepage: "https://github.com/github/copilot-cli", npm: "@github/copilot",
		changelog:    "https://github.com/github/copilot-cli/blob/main/changelog.md",
		changelogRaw: "https://raw.githubusercontent.com/github/copilot-cli/main/changelog.md"},
	"t3": {name: "T3 Code", vendor: "Ping Labs", homepage: "https://github.com/pingdotgg/t3code", npm: "t3",
		repo: "pingdotgg/t3code", language: "typescript", tag: "v%s", changelog: "https://github.com/pingdotgg/t3code/releases", secondAgent: "claude", requiredChecks: []string{"relay.telemetry"}},
	"cursor": {name: "Cursor", vendor: "Anysphere", homepage: "https://cursor.com"},
}

func metaOf(id string) harnessMeta {
	if m, ok := harnesses[id]; ok {
		return m
	}
	return harnessMeta{name: id}
}

func (m harnessMeta) source() *SourceInfo {
	if m.repo == "" {
		return nil
	}
	return &SourceInfo{Repo: m.repo, URL: "https://github.com/" + m.repo, Language: m.language}
}

func (m harnessMeta) compare(from, to string) string {
	if m.repo == "" || m.tag == "" {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/compare/%s...%s", m.repo, fmt.Sprintf(m.tag, from), fmt.Sprintf(m.tag, to))
}

func versionLess(a, b string) bool { return refdiff.VersionLess(a, b) }

var (
	linkFetcher = fetchPage
	fetcher     = func(url string) ([]byte, error) {
		body, _, err := fetchPage(url)
		return body, err
	}
)

func fetchPage(url string) ([]byte, string, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, "", err
	}
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" && strings.HasPrefix(url, "https://api.github.com/") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%s: %s", url, resp.Status)
	}
	const maxBytes = 64 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(body)) > maxBytes {
		return nil, "", fmt.Errorf("%s: response exceeds %d bytes", url, maxBytes)
	}
	return body, e2e.NextLink(strings.Join(resp.Header.Values("Link"), ", ")), nil
}

func releaseDates(m harnessMeta) map[string]time.Time {
	if m.feed != "" {
		return feedDates(m.feed)
	}
	if m.githubReleases != "" {
		return githubReleaseDates(m.githubReleases)
	}
	if m.npm == "" {
		return nil
	}
	dates := npmDates(m.npm)
	if dates == nil || m.npmNext == "" {
		return dates
	}
	for v, at := range npmDates(m.npmNext) {
		if _, ok := dates[v]; !ok {
			dates[v] = at
		}
	}
	return dates
}

const maxGitHubReleasePages = 50

func githubReleaseDates(repo string) map[string]time.Time {
	out := map[string]time.Time{}
	next := "https://api.github.com/repos/" + repo + "/releases?per_page=100"
	seen := map[string]bool{}
	for page := 0; next != "" && page < maxGitHubReleasePages && !seen[next]; page++ {
		seen[next] = true
		data, nextURL, err := linkFetcher(next)
		if err != nil {
			if page == 0 {
				return nil
			}
			break
		}
		var rels []struct {
			TagName     string    `json:"tag_name"`
			Draft       bool      `json:"draft"`
			Prerelease  bool      `json:"prerelease"`
			PublishedAt time.Time `json:"published_at"`
		}
		if json.Unmarshal(data, &rels) != nil {
			if page == 0 {
				return nil
			}
			break
		}
		for _, r := range rels {
			if r.Draft || r.Prerelease || r.PublishedAt.IsZero() {
				continue
			}
			if v := strings.TrimPrefix(r.TagName, "v"); v != "" {
				out[v] = r.PublishedAt
			}
		}
		next = nextURL
	}
	return out
}

func npmDates(pkg string) map[string]time.Time {
	data, err := fetcher("https://registry.npmjs.org/" + strings.ReplaceAll(pkg, "/", "%2F"))
	if err != nil {
		return nil
	}
	var doc struct {
		Time map[string]time.Time `json:"time"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil
	}
	return doc.Time
}

func feedDates(harness string) map[string]time.Time {
	data, err := fetcher(e2e.DesktopFeeds[harness])
	if err != nil {
		return nil
	}
	releases, err := e2e.ParseDesktopFeed(harness, data)
	if err != nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, r := range releases {
		if !r.Released.IsZero() {
			out[r.Version] = r.Released
		}
	}
	return out
}

type changelogs struct {
	markdown map[string]map[string]string
}

var versionHeading = regexp.MustCompile(`(?m)^#{1,3}\s*\[?v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)\]?.*$`)

func changelogSections(md string) map[string]string {
	out := map[string]string{}
	locs := versionHeading.FindAllStringSubmatchIndex(md, -1)
	for i, loc := range locs {
		end := len(md)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		out[md[loc[2]:loc[3]]] = strings.TrimSpace(md[loc[1]:end])
	}
	return out
}

func (c *changelogs) of(harness, version string) *ChangelogNote {
	m := metaOf(harness)
	if m.changelogRaw != "" {
		if c.markdown == nil {
			c.markdown = map[string]map[string]string{}
		}
		secs, ok := c.markdown[harness]
		if !ok {
			if data, err := fetcher(m.changelogRaw); err == nil {
				secs = changelogSections(string(data))
			}
			c.markdown[harness] = secs
		}
		if text, ok := secs[version]; ok {
			return refdiff.BoundedNote(m.changelog, text)
		}
		return nil
	}
	if m.repo == "" || m.tag == "" {
		return nil
	}
	tag := fmt.Sprintf(m.tag, version)
	data, err := fetcher("https://api.github.com/repos/" + m.repo + "/releases/tags/" + tag)
	if err != nil {
		return nil
	}
	var rel struct {
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
	}
	if json.Unmarshal(data, &rel) != nil || strings.TrimSpace(rel.Body) == "" {
		return nil
	}
	note := releaseNote(harness, ChangelogNote{URL: rel.HTMLURL, Text: strings.TrimSpace(rel.Body)})
	return &note
}

func releaseNote(harness string, note ChangelogNote) ChangelogNote {
	if harness == "dsh" {
		note.Text = deepSeekEnglish(note.Text)
	}
	return note.Bounded()
}

var (
	deepSeekEnglishLink = regexp.MustCompile(`\[English\]\(#(en-[\w.-]+|english)\)`)
	deepSeekHeading     = regexp.MustCompile(`^<h([23]) id="([^"]+)">([^<]+)</h[23]>$`)
)

func deepSeekEnglish(text string) string {
	nav, body, _ := strings.Cut(text, "\n")
	link := deepSeekEnglishLink.FindStringSubmatch(nav)
	if !strings.HasPrefix(nav, "[中文](#") || link == nil {
		return text
	}
	for line := range strings.Lines(body) {
		body = body[len(line):]
		heading := strings.TrimSpace(line)
		if m := deepSeekHeading.FindStringSubmatch(heading); m != nil && m[2] == link[1] {
			level := "###"
			if m[1] == "2" {
				level = "##"
			}
			line = strings.Replace(line, heading, level+" "+m[3], 1)
		} else if link[1] != "english" || heading != "## English" {
			continue
		}
		if strings.TrimSpace(body) != "" {
			return line + body
		}
	}
	return text
}
