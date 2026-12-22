package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

type Spotted struct {
	Harness  string        `json:"harness"`
	Name     string        `json:"name"`
	Version  string        `json:"version"`
	Previous string        `json:"previous"`
	URL      string        `json:"url"`
	Unlisted []Sighting    `json:"unlisted_models"`
	Slack    *SlackMessage `json:"slack"`
}

type spotter struct {
	listed *listedModels
	models func(harness, version string) ([]string, error)
	warn   io.Writer
}

func (sp spotter) spot(dir string, builds []buildID) ([]Spotted, error) {
	out := []Spotted{}
	if sp.listed == nil {
		sp.warnf("no list of the models vendors document: no build is scanned")
		return out, nil
	}
	versions := map[string][]string{}
	for _, b := range builds {
		if e2e.ScansModels(b.harness) {
			versions[b.harness] = append(versions[b.harness], b.version)
		}
	}
	for _, harness := range slices.Sorted(maps.Keys(versions)) {
		published, err := newestIndexed(dir, harness)
		if err != nil {
			return nil, err
		}
		if published == "" {
			sp.warnf("%s: no published build to compare with", harness)
			continue
		}
		out = append(out, sp.newer(harness, published, versions[harness])...)
	}
	return out, nil
}

func (sp spotter) newer(harness, published string, versions []string) []Spotted {
	versions = slices.DeleteFunc(slices.Clone(versions), func(v string) bool { return !versionLess(published, v) })
	if len(versions) == 0 {
		return nil
	}
	slices.SortFunc(versions, refdiff.VersionCompare)
	before, err := sp.models(harness, published)
	if err != nil {
		sp.warnf("%s %s, the build to compare with: %v", harness, published, err)
		return nil
	}
	seen := map[string]bool{}
	for _, id := range before {
		seen[modelKey(id)] = true
	}
	var out []Spotted
	previous := published
	for _, v := range slices.Compact(versions) {
		ids, err := sp.models(harness, v)
		if err != nil {
			sp.warnf("%s %s: %v", harness, v, err)
			continue
		}
		var unlisted []Sighting
		for _, id := range ids {
			key := modelKey(id)
			if vendor := sp.listed.unlistedVendor(id); vendor != "" && !seen[key] {
				unlisted = append(unlisted, Sighting{ID: id, Vendor: vendor, Uses: []string{binaryUse}})
			}
			seen[key] = true
		}
		if len(unlisted) > 0 {
			out = append(out, spotted(harness, v, previous, unlisted))
		}
		previous = v
	}
	return out
}

func (sp spotter) warnf(format string, args ...any) {
	fmt.Fprintf(sp.warn, "::warning::"+format+"\n", args...)
}

func newestIndexed(dir, harness string) (string, error) {
	var index HarnessIndex
	if err := readJSON(filepath.Join(dir, harness, "index.json"), &index); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("%s's published index: %w", harness, err)
	}
	newest := ""
	for _, v := range index.Versions {
		if newest == "" || versionLess(newest, v.Version) {
			newest = v.Version
		}
	}
	return newest, nil
}

func spotted(harness, version, previous string, unlisted []Sighting) Spotted {
	meta := metaOf(harness)
	s := Spotted{Harness: harness, Name: meta.name, Version: version, Previous: previous, Unlisted: unlisted,
		URL: fmt.Sprintf("https://www.npmjs.com/package/%s/v/%s", meta.npm, version)}
	ids := make([]string, len(unlisted))
	lines := make([]string, len(unlisted))
	for i, m := range unlisted {
		ids[i] = m.ID
		lines[i] = fmt.Sprintf("• `%s`, not yet in %s's docs", slackEscape(m.ID), slackEscape(m.Vendor))
	}
	what := plural(len(unlisted), "New model", "New models") + fmt.Sprintf(" in %s %s", s.Name, version)
	s.Slack = &SlackMessage{Text: fmt.Sprintf("%s: %s (%s)", what, strings.Join(ids, ", "), s.URL), Blocks: []SlackBlock{
		slackSection(fmt.Sprintf(":eyes: *%s*\n%s", what, strings.Join(lines, "\n"))),
		slackSection(fmt.Sprintf("Named in the <%s|new build>, not in %s. Compatibility checks are still running.", s.URL, previous)),
	}}
	return s
}
