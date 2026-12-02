package main

import (
	"cmp"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e"
)

type Release struct {
	Harness  string         `json:"harness"`
	Name     string         `json:"name"`
	Version  string         `json:"version"`
	Previous string         `json:"previous,omitempty"`
	Compare  string         `json:"compare,omitempty"`
	Checks   int            `json:"checks"`
	Failed   []FailedCheck  `json:"failed,omitempty"`
	Fields   *ReleaseFields `json:"fields,omitempty"`
}

type FailedCheck struct {
	Capability string `json:"capability"`
	Platform   string `json:"platform"`
}

type ReleaseFields struct {
	First       bool `json:"first,omitempty"`
	Partial     bool `json:"partial,omitempty"`
	Surfaces    int  `json:"surfaces,omitempty"`
	Keys        int  `json:"keys,omitempty"`
	NewSurfaces int  `json:"new_surfaces,omitempty"`
	Added       int  `json:"added,omitempty"`
	Removed     int  `json:"removed,omitempty"`
	Unseen      int  `json:"unseen,omitempty"`
	Withheld    int  `json:"withheld,omitempty"`
}

func (r Release) Passed() bool { return r.Checks > 0 && len(r.Failed) == 0 }

func releases(hist map[string]Entry, cat Catalog, rows []e2e.CompatRow, fields []e2e.FieldRow, hs []HarnessDrift, ran censusRuns) []Release {
	known := map[string][]string{}
	for _, e := range hist {
		if e.Result != "not run" {
			known[e.Harness] = append(known[e.Harness], e.Version)
		}
	}
	for _, c := range cat.Censuses {
		known[c.Harness] = append(known[c.Harness], c.Version)
	}
	type build struct{ harness, version string }
	checks := map[build]map[FailedCheck]bool{}
	failed := map[build][]FailedCheck{}
	var builds []build
	newest := map[string]string{}
	for h, vs := range known {
		newest[h] = slices.MaxFunc(vs, compareVersions)
	}
	add := func(b build) {
		if versionLess(newest[b.harness], b.version) && !slices.Contains(builds, b) {
			builds = append(builds, b)
		}
	}
	for _, r := range rows {
		if r.Result == "not run" {
			continue
		}
		b := build{r.Harness, r.Version}
		add(b)
		if checks[b] == nil {
			checks[b] = map[FailedCheck]bool{}
		}
		c := FailedCheck{Capability: r.Capability, Platform: r.Platform}
		checks[b][c] = true
		if r.Result == "fail" && !slices.Contains(failed[b], c) {
			failed[b] = append(failed[b], c)
		}
	}
	for _, f := range fields {
		add(build{f.Harness, f.Version})
	}
	slices.SortFunc(builds, func(a, b build) int {
		return cmp.Or(strings.Compare(a.harness, b.harness), compareVersions(a.version, b.version))
	})
	var out []Release
	for _, b := range builds {
		r := Release{Harness: b.harness, Name: harnessName(b.harness), Version: b.version, Checks: len(checks[b]), Failed: failed[b]}
		for _, v := range known[b.harness] {
			if versionLess(v, b.version) && versionLess(r.Previous, v) {
				r.Previous = v
			}
		}
		slices.SortFunc(r.Failed, func(x, y FailedCheck) int {
			return cmp.Or(strings.Compare(x.Capability, y.Capability), strings.Compare(x.Platform, y.Platform))
		})
		for _, h := range hs {
			if h.Harness == b.harness {
				r.Fields = h.fieldsOf(b.version, fields, ran)
			}
		}
		out = append(out, r)
	}
	return out
}

func compareVersions(a, b string) int {
	switch {
	case versionLess(a, b):
		return -1
	case versionLess(b, a):
		return 1
	}
	return 0
}

func (h HarnessDrift) fieldsOf(v string, rows []e2e.FieldRow, ran censusRuns) *ReleaseFields {
	first := map[string]string{}
	surfaces, keys := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		if r.Harness != h.Harness {
			continue
		}
		for _, id := range []string{r.Surface, fieldID(r.Surface, r.Key)} {
			if was, ok := first[id]; !ok || versionLess(r.Version, was) {
				first[id] = r.Version
			}
		}
		if r.Version == v {
			surfaces[r.Surface], keys[fieldID(r.Surface, r.Key)] = true, true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	n := night{harness: h.Harness, ran: ran}
	f := &ReleaseFields{First: h.First, Partial: n.partial(v), Surfaces: len(surfaces), Keys: len(keys)}
	gone := func(in string) bool { return in == v || in == "" && h.lastJudged() == v }
	for _, s := range h.NewSurfaces {
		if first[s.Surface] == v {
			f.NewSurfaces++
		}
	}
	for _, c := range h.Added {
		if first[fieldID(c.Surface, c.Key)] == v {
			f.Added++
		}
	}
	for _, c := range h.Withheld {
		if first[fieldID(c.Surface, c.Key)] == v {
			f.Withheld++
		}
	}
	for _, c := range h.Removed {
		if gone(c.In) {
			f.Removed++
		}
	}
	for _, s := range h.Unseen {
		if gone(s.In) {
			f.Unseen++
		}
	}
	return f
}

func (d Drift) otherCompat() []CompatChange {
	return slices.DeleteFunc(slices.Clone(d.Compat), func(c CompatChange) bool {
		if i := slices.IndexFunc(d.Status, func(s Status) bool { return s.Harness == c.Harness && s.Version == c.Version }); i >= 0 {
			return !(c.From == "fail" && c.To == "pass" && !d.Status[i].Fixed)
		}
		return c.From == "" && slices.ContainsFunc(d.Releases, func(r Release) bool { return r.Harness == c.Harness && r.Version == c.Version })
	})
}
