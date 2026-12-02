package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/sourcelink"
)

type SourceRef = sourcelink.Ref

type (
	needle = sourcelink.Needle
	hit    = sourcelink.Hit
)

type SourceSays struct {
	Version    string      `json:"version"`
	Gone       bool        `json:"gone,omitempty"`
	Refs       []SourceRef `json:"refs,omitempty"`
	More       int         `json:"more,omitempty"`
	Previous   string      `json:"previous,omitempty"`
	Before     []SourceRef `json:"before,omitempty"`
	BeforeMore int         `json:"before_more,omitempty"`
}

const (
	maxRefs     = 2
	maxUnplaced = 3
)

var openSource = sourcelink.Download

func surfaceName(surface string) (string, bool) {
	signal, rest, _ := strings.Cut(surface, "/")
	switch signal {
	case "logs", "metrics":
		rest = strings.TrimSuffix(rest, "/exemplars")
	case "traces":
		if _, event, ok := strings.Cut(rest, "/events/"); ok {
			rest = event
		}
		rest = strings.TrimSuffix(rest, "/links")
	default:
		return "", false
	}
	if rest == "" || strings.ContainsAny(rest, "{(") {
		return "", false
	}
	return rest, true
}

type finding struct {
	name    string
	surface bool
	within  string
	gone    bool
	in      string
	from    string
	says    **SourceSays
}

func (f finding) names() []needle {
	if f.surface {
		return []needle{{Text: f.name}}
	}
	return []needle{{Text: f.name}, {Text: f.name, Field: true}}
}

func (f finding) needles() []needle {
	if f.within != "" {
		return append(f.names(), needle{Text: f.within})
	}
	return f.names()
}

func (h *HarnessDrift) findings() []finding {
	var out []finding
	for i := range h.NewSurfaces {
		if name, ok := surfaceName(h.NewSurfaces[i].Surface); ok {
			out = append(out, finding{name: name, surface: true, from: h.NewSurfaces[i].From, says: &h.NewSurfaces[i].Source})
		}
	}
	for _, list := range []struct {
		cs   []FieldChange
		gone bool
	}{{h.Added, false}, {h.Withheld, false}, {h.Removed, true}} {
		for i := range list.cs {
			within, _ := surfaceName(list.cs[i].Surface)
			out = append(out, finding{name: list.cs[i].Key, within: within, gone: list.gone, in: list.cs[i].In, from: list.cs[i].From, says: &list.cs[i].Source})
		}
	}
	for i := range h.Unseen {
		if name, ok := surfaceName(h.Unseen[i].Surface); ok {
			out = append(out, finding{name: name, surface: true, gone: true, in: h.Unseen[i].In, says: &h.Unseen[i].Source})
		}
	}
	return out
}

func linkSources(d *Drift, known map[string][]string) {
	for i := range d.Releases {
		r := &d.Releases[i]
		if s, ok := sourcelink.Sources[r.Harness]; ok && r.Previous != "" {
			r.Compare = s.Compare(r.Previous, r.Version)
		}
	}
	lib := sourcelink.New("")
	lib.Open = func(repo, tag string) (io.ReadCloser, error) { return openSource(repo, tag) }
	defer lib.Close()
	for i := range d.Harnesses {
		h := &d.Harnesses[i]
		s, ok := sourcelink.Sources[h.Harness]
		if !ok {
			continue
		}
		base := h.Previous
		if h.Since != "" {
			base = h.Since
		}
		if base != "" && versionLess(base, h.Version) {
			h.Compare = s.Compare(base, h.Version)
		}
		fs := h.findings()
		if len(fs) == 0 {
			continue
		}
		builds := func(f finding) (at, before string) {
			if !f.gone {
				if f.from != "" {
					return f.from, ""
				}
				return h.Version, ""
			}
			at = f.in
			if at == "" {
				at = h.lastJudged()
			}
			before = base
			if i := slices.Index(h.Chain, at); i > 0 {
				before = h.Chain[i-1]
			}
			if before == "" || !versionLess(before, at) {
				before = ""
			}
			return at, before
		}
		names := slices.Clone(known[h.Harness])
		for _, f := range fs {
			if f.within != "" {
				names = append(names, f.within)
			}
		}
		need := map[string]map[needle]bool{}
		want := func(version string, ns []needle) {
			if need[version] == nil {
				need[version] = map[needle]bool{}
				for _, name := range names {
					need[version][needle{Text: name}] = true
				}
			}
			for _, n := range ns {
				need[version][n] = true
			}
		}
		for _, f := range fs {
			at, before := builds(f)
			want(at, f.needles())
			if before != "" {
				want(before, f.needles())
			}
		}
		hits := map[string]map[needle][]hit{}
		for _, version := range slices.Sorted(maps.Keys(need)) {
			found, err := lib.Scan(s, version, need[version])
			if err != nil {
				d.SourceErrors = append(d.SourceErrors, fmt.Sprintf("%s %s: %v", h.Name, version, err))
				continue
			}
			hits[version] = found
		}
		for _, f := range fs {
			atVersion, beforeVersion := builds(f)
			hitsAt, hitsBefore := hits[atVersion], hits[beforeVersion]
			if hitsAt == nil {
				continue
			}
			at, atBeside, placed := rank(f, hitsAt, owners(hitsAt, names))
			says := &SourceSays{Version: atVersion, Gone: f.gone && beforeVersion != ""}
			if says.Gone && hitsBefore != nil {
				before, beforeBeside, beforePlaced := rank(f, hitsBefore, owners(hitsBefore, names))
				if beforeBeside && !atBeside {
					at, placed = nil, true
				}
				if beforePlaced {
					says.Previous = beforeVersion
					says.Before, says.BeforeMore = refs(s, beforeVersion, before)
				}
			}
			if !placed || (says.Gone && says.Previous == "" && f.within != "" && !atBeside) {
				continue
			}
			says.Refs, says.More = refs(s, atVersion, at)
			*f.says = says
		}
	}
}

func rank(f finding, hits map[needle][]hit, owned map[string][]owner) (all []hit, beside, placed bool) {
	for _, n := range f.names() {
		for _, h := range hits[n] {
			if !slices.Contains(all, h) {
				all = append(all, h)
			}
		}
	}
	unplaced := func() ([]hit, bool, bool) {
		if !f.surface && len(all) > maxUnplaced {
			return nil, false, false
		}
		return all, false, true
	}
	within := hits[needle{Text: f.within}]
	if f.within == "" || len(within) == 0 {
		return unplaced()
	}
	distance := func(h hit) int {
		best, d := "", -1
		for _, o := range owned[h.Path] {
			if o.fn != h.Fn {
				continue
			}
			od := abs(o.line - h.Line)
			if d < 0 || od < d || (od == d && o.name == f.within) {
				best, d = o.name, od
			}
		}
		if best != f.within {
			return -1
		}
		return d
	}
	var near []hit
	for _, h := range all {
		if distance(h) >= 0 {
			near = append(near, h)
		}
	}
	if len(near) == 0 {
		return unplaced()
	}
	slices.SortStableFunc(near, func(a, b hit) int { return distance(a) - distance(b) })
	return near, true, true
}

type owner struct {
	line, fn int
	name     string
}

func owners(hits map[needle][]hit, names []string) map[string][]owner {
	out := map[string][]owner{}
	for _, name := range names {
		for _, h := range hits[needle{Text: name}] {
			out[h.Path] = append(out[h.Path], owner{h.Line, h.Fn, name})
		}
	}
	return out
}

func knownSurfaces(cat Catalog, rows []e2e.FieldRow) map[string][]string {
	set := map[string]map[string]bool{}
	add := func(harness, surface string) {
		if name, ok := surfaceName(surface); ok {
			if set[harness] == nil {
				set[harness] = map[string]bool{}
			}
			set[harness][name] = true
		}
	}
	for _, f := range cat.Fields {
		add(f.Harness, f.Surface)
	}
	for _, r := range rows {
		add(r.Harness, r.Surface)
	}
	out := map[string][]string{}
	for h, names := range set {
		out[h] = slices.Sorted(maps.Keys(names))
	}
	return out
}

func refs(s sourcelink.Source, version string, hits []hit) ([]SourceRef, int) {
	var out []SourceRef
	for _, h := range hits[:min(len(hits), maxRefs)] {
		out = append(out, SourceRef{Path: h.Path, Line: h.Line, URL: s.Blob(version, h.Path, h.Line)})
	}
	return out, len(hits) - len(out)
}

func abs(n int) int { return max(n, -n) }
