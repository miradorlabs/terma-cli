package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Sighting struct {
	ID     string   `json:"id"`
	Vendor string   `json:"vendor"`
	Uses   []string `json:"uses"`
}

type listedModels struct {
	vendors map[string]string
	ids     map[string]bool
}

const binaryUse = "named in the build"

var (
	modelVendors = []struct{ prefix, vendor string }{
		{"claude-", "anthropic"}, {"gpt-", "openai"}, {"gemini-", "google"}, {"grok-", "xai"},
	}
	modelVariantRE = regexp.MustCompile(`\[[^\]]*\]$`)
	modelDateRE    = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2}|latest)$`)
)

func readListedModels(path string) (*listedModels, error) {
	var index struct {
		Vendors []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"vendors"`
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := readOptional(path, &index); err != nil {
		return nil, err
	}
	if len(index.Vendors) == 0 || len(index.Models) == 0 {
		return nil, nil
	}
	l := &listedModels{vendors: map[string]string{}, ids: map[string]bool{}}
	for _, v := range index.Vendors {
		l.vendors[v.ID] = v.Name
	}
	for _, m := range index.Models {
		l.ids[modelKey(m.ID)] = true
	}
	return l, nil
}

func modelID(id string) string {
	id = modelVariantRE.ReplaceAllString(strings.ToLower(strings.TrimSpace(id)), "")
	id = id[strings.LastIndex(id, "/")+1:]
	if _, after, ok := strings.Cut(id, "anthropic."); ok {
		return after
	}
	return id
}

func modelKey(id string) string {
	return modelDateRE.ReplaceAllString(strings.ReplaceAll(modelID(id), ".", "-"), "")
}

func (l *listedModels) unlistedVendor(id string) string {
	for _, v := range modelVendors {
		if strings.HasPrefix(id, v.prefix) && !l.ids[modelKey(id)] {
			return l.vendors[v.vendor]
		}
	}
	return ""
}

func binaryModels(s *Snapshot) []string { return anyStrings(s.Binary["models"]) }

func namedModels(s *Snapshot) (order []string, uses map[string][]string) {
	uses = map[string][]string{}
	add := func(v any, use string) {
		raw, _ := v.(string)
		id := modelID(raw)
		if id == "" {
			return
		}
		if _, ok := uses[id]; !ok {
			order = append(order, id)
		}
		if use != "" && !slices.Contains(uses[id], use) {
			uses[id] = append(uses[id], use)
		}
	}
	add(s.Model["default"], "default model")
	aliases, _ := s.Model["aliases"].(map[string]any)
	for _, name := range sortedNames(aliases) {
		if !strings.Contains(name, "[") {
			add(aliases[name], "alias "+name)
		}
	}
	prices, _ := s.Model["prices"].(map[string]any)
	for _, id := range sortedNames(prices) {
		add(id, priceUse(prices[id]))
	}
	for _, turn := range sortedNames(s.Behavior) {
		m, _ := s.Behavior[turn].(map[string]any)
		add(m["model"], strings.ReplaceAll(turn, "_", " "))
	}
	for _, r := range s.SideRequests {
		m, _ := r.(map[string]any)
		add(m["model"], "side requests")
	}
	for _, id := range binaryModels(s) {
		if id = modelID(id); len(uses[id]) == 0 {
			add(id, binaryUse)
		}
	}
	return order, uses
}

func priceUse(v any) string {
	m, _ := v.(map[string]any)
	in, okIn := m["input"].(float64)
	out, okOut := m["output"].(float64)
	if !okIn || !okOut || m["unit"] != "USD per million tokens" {
		return ""
	}
	dollars := func(f float64) string { return "$" + strconv.FormatFloat(f, 'f', -1, 64) }
	return "priced " + dollars(in) + " in / " + dollars(out) + " out per Mtok"
}

func sortedNames(m map[string]any) []string {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

type seenModels struct {
	ids     map[string]bool
	scanned bool
}

func (seen *seenModels) add(s *Snapshot) {
	if seen.ids == nil {
		seen.ids = map[string]bool{}
	}
	order, _ := namedModels(s)
	for _, id := range order {
		seen.ids[modelKey(id)] = true
	}
	if completeProfile(s) {
		seen.scanned = len(binaryModels(s)) > 0
	}
}

func (l *listedModels) sightings(s *Snapshot, seen seenModels) []Sighting {
	if l == nil {
		return nil
	}
	var out []Sighting
	order, uses := namedModels(s)
	for _, id := range order {
		vendor := l.unlistedVendor(id)
		if vendor == "" || seen.ids[modelKey(id)] || !seen.scanned && slices.Equal(uses[id], []string{binaryUse}) {
			continue
		}
		out = append(out, Sighting{ID: id, Vendor: vendor, Uses: uses[id]})
	}
	return out
}

func sightingLine(s Sighting) string {
	return fmt.Sprintf("Names %s, not yet in %s's docs", s.ID, s.Vendor)
}

func slackSightings(sightings []Sighting) string {
	lines := []string{":eyes: *" + plural(len(sightings), "Names a model its vendor has not listed", "Names models their vendors have not listed") + "*"}
	for _, s := range sightings {
		line := fmt.Sprintf("• `%s` (%s)", slackEscape(s.ID), slackEscape(s.Vendor))
		if len(s.Uses) > 0 {
			line += ": " + slackEscape(strings.Join(s.Uses, ", "))
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
