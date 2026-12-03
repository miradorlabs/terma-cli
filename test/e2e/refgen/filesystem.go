package main

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e"
)

func isFilesScenario(p e2e.Profile) bool { return strings.HasSuffix(p.Scenario, "ProfileFiles") }

func (n night) deriveFilesystem(s *Snapshot, id buildID) {
	failed := map[string]bool{}
	for _, p := range n.profiles {
		if p.Harness != id.harness || p.Version != id.version {
			continue
		}
		raw, ok := p.Probes["filesystem"]
		if !ok {
			continue
		}
		var probe map[string]any
		if json.Unmarshal(raw, &probe) != nil {
			continue
		}
		if dropped, _ := probe["dropped"].(map[string]any); dropped["lost"] != nil {
			continue
		}
		platform, _ := probe["platform"].(string)
		if platform == "" {
			platform = p.Platform
		}
		if s.Filesystem == nil {
			s.Filesystem = map[string]any{}
		}
		if _, have := s.Filesystem[platform]; have && (p.Failed || !failed[platform]) {
			continue
		}
		s.Filesystem[platform] = literalsReplaced(probe, p)
		failed[platform] = p.Failed
	}
}

func literalsReplaced(v any, p e2e.Profile) any {
	lits := make([]string, 0, len(p.Placeholders))
	for lit := range p.Placeholders {
		if len(lit) >= 4 {
			lits = append(lits, lit)
		}
	}
	sort.Slice(lits, func(i, j int) bool { return len(lits[i]) > len(lits[j]) })
	var version *regexp.Regexp
	if len(p.Version) >= 5 {
		version = regexp.MustCompile(`(^|[^\w.])` + regexp.QuoteMeta(p.Version) + `($|[^\w])`)
	}
	return walkStrings(v, func(s string) string {
		for _, lit := range lits {
			s = strings.ReplaceAll(s, lit, p.Placeholders[lit])
		}
		if version != nil {
			s = version.ReplaceAllString(s, "${1}<version>${2}")
		}
		return s
	})
}

func mergeFilesystem(old, tonight any) any {
	o, _ := old.(map[string]any)
	t, _ := tonight.(map[string]any)
	if o == nil || t == nil {
		return tonight
	}
	out := map[string]any{}
	for k, v := range o {
		out[k] = v
	}
	for k, v := range t {
		out[k] = v
	}
	return out
}

var fsParts = []struct{ name, under string }{
	{"paths", ""}, {"exec", ""}, {"listening", "sockets"}, {"connections", "sockets"}, {"unix", "sockets"},
}

func markUnobservedFilesystem(versions []string, byVersion map[string]*Snapshot) {
	type keys = map[string]map[string]bool
	partOf := func(probe map[string]any, name, under string) map[string]any {
		m := probe
		if under != "" {
			m, _ = probe[under].(map[string]any)
		}
		v, _ := m[name].(map[string]any)
		return v
	}
	platforms := map[string]bool{}
	for _, v := range versions {
		for plat, raw := range byVersion[v].Filesystem {
			platforms[plat] = true
			if m, ok := raw.(map[string]any); ok {
				delete(m, "unobserved")
			}
		}
	}
	for plat := range platforms {
		per := make([]keys, len(versions))
		for i, v := range versions {
			probe, _ := byVersion[v].Filesystem[plat].(map[string]any)
			if probe == nil {
				continue
			}
			per[i] = keys{}
			for _, part := range fsParts {
				per[i][part.name] = map[string]bool{}
				for k := range partOf(probe, part.name, part.under) {
					per[i][part.name][k] = true
				}
			}
		}
		gaps := make([]map[string]any, len(versions))
		for _, part := range fsParts {
			sets := make([]map[string]bool, len(versions))
			for i := range versions {
				if per[i] != nil {
					sets[i] = per[i][part.name]
				}
			}
			for i, missed := range missedBetween(sets) {
				if len(missed) > 0 {
					if gaps[i] == nil {
						gaps[i] = map[string]any{}
					}
					gaps[i][part.name] = missed
				}
			}
		}
		for i, v := range versions {
			if len(gaps[i]) > 0 {
				byVersion[v].Filesystem[plat].(map[string]any)["unobserved"] = gaps[i]
			}
		}
	}
}
