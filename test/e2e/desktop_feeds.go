package e2e

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"slices"
	"sort"
	"time"
)

type DesktopRelease struct {
	Version  string
	Build    string
	URL      string
	Released time.Time
}

const (
	claudeDesktopFeed = "https://downloads.claude.ai/releases/darwin/universal/RELEASES.json"
	codexDesktopFeed  = "https://persistent.oaistatic.com/codex-app-prod/appcast.xml"
)

var DesktopFeeds = map[string]string{"claude-desktop": claudeDesktopFeed, "codex-desktop": codexDesktopFeed}

func ParseDesktopFeed(harness string, data []byte) ([]DesktopRelease, error) {
	if harness == "claude-desktop" {
		return parseSquirrelFeed(data)
	}
	return parseAppcast(data)
}

func claudeDesktopReleases() ([]DesktopRelease, error) {
	data, err := fetch(claudeDesktopFeed)
	if err != nil {
		return nil, err
	}
	return parseSquirrelFeed(data)
}

func parseSquirrelFeed(data []byte) ([]DesktopRelease, error) {
	var feed struct {
		Releases []struct {
			UpdateTo struct {
				Version string    `json:"version"`
				URL     string    `json:"url"`
				PubDate time.Time `json:"pub_date"`
			} `json:"updateTo"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(data, &feed); err != nil {
		return nil, fmt.Errorf("RELEASES.json: %w", err)
	}
	var out []DesktopRelease
	for _, r := range feed.Releases {
		if u := r.UpdateTo; u.Version != "" && u.URL != "" {
			if err := CheckPathName("Claude Desktop's RELEASES.json version", u.Version); err != nil {
				return nil, err
			}
			out = append(out, DesktopRelease{Version: u.Version, URL: u.URL, Released: u.PubDate})
		}
	}
	return sortReleases(out), nil
}

func codexDesktopReleases() ([]DesktopRelease, error) {
	data, err := fetch(codexDesktopFeed)
	if err != nil {
		return nil, err
	}
	return parseAppcast(data)
}

func parseAppcast(data []byte) ([]DesktopRelease, error) {
	var feed struct {
		Items []struct {
			PubDate   string `xml:"pubDate"`
			Version   string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle version"`
			Short     string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle shortVersionString"`
			Enclosure struct {
				URL string `xml:"url,attr"`
			} `xml:"enclosure"`
		} `xml:"channel>item"`
	}
	if err := xml.Unmarshal(data, &feed); err != nil {
		return nil, err
	}
	var out []DesktopRelease
	for _, it := range feed.Items {
		if it.Short == "" || it.Enclosure.URL == "" {
			continue
		}
		if err := CheckPathName("the appcast's version", it.Short); err != nil {
			return nil, err
		}
		at, _ := time.Parse(time.RFC1123Z, it.PubDate)
		out = append(out, DesktopRelease{Version: it.Short, Build: it.Version, URL: it.Enclosure.URL, Released: at.UTC()})
	}
	return sortReleases(out), nil
}

func sortReleases(rs []DesktopRelease) []DesktopRelease {
	sort.SliceStable(rs, func(i, j int) bool { return versionLess(rs[i].Version, rs[j].Version) })
	return slices.CompactFunc(rs, func(a, b DesktopRelease) bool { return a.Version == b.Version })
}
