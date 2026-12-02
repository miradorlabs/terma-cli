package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e"
)

type Status struct {
	Harness       string        `json:"harness"`
	Name          string        `json:"name"`
	Version       string        `json:"version"`
	Checks        int           `json:"checks"`
	Failed        []FailedCheck `json:"failed,omitempty"`
	Release       *Release      `json:"release,omitempty"`
	OlderFailed   []string      `json:"older_failed,omitempty"`
	AlsoNew       []string      `json:"also_new,omitempty"`
	AlsoUnchecked []string      `json:"also_unchecked,omitempty"`
	Untested      string        `json:"untested,omitempty"`
	UntestedNew   bool          `json:"untested_new,omitempty"`
	Why           string        `json:"why,omitempty"`
	Regressed     bool          `json:"regressed,omitempty"`
	Fixed         bool          `json:"fixed,omitempty"`
}

func (s Status) Passed() bool { return s.Checks > 0 && len(s.Failed) == 0 }

func statuses(rows []e2e.CompatRow, rs []Release, compat []CompatChange, hist map[string]Entry) []Status {
	type build struct{ harness, version string }
	checks := map[build]map[FailedCheck]bool{}
	failed := map[build][]FailedCheck{}
	passed := map[build]map[FailedCheck]bool{}
	why := map[build]string{}
	newest, newestRun := map[string]string{}, map[string]string{}
	for _, r := range rows {
		b := build{r.Harness, r.Version}
		if v, ok := newest[r.Harness]; !ok || versionLess(v, r.Version) {
			newest[r.Harness] = r.Version
		}
		if r.Result == "not run" {
			if r.Why != "" {
				why[b] = r.Why
			}
			continue
		}
		if v, ok := newestRun[r.Harness]; !ok || versionLess(v, r.Version) {
			newestRun[r.Harness] = r.Version
		}
		if checks[b] == nil {
			checks[b] = map[FailedCheck]bool{}
		}
		c := FailedCheck{Capability: r.Capability, Platform: r.Platform}
		checks[b][c] = true
		if r.Result == "fail" && !slices.Contains(failed[b], c) {
			failed[b] = append(failed[b], c)
		}
		if r.Result == "pass" {
			if passed[b] == nil {
				passed[b] = map[FailedCheck]bool{}
			}
			passed[b][c] = true
		}
	}
	for _, r := range rs {
		if v, ok := newest[r.Harness]; !ok || versionLess(v, r.Version) {
			newest[r.Harness] = r.Version
		}
	}
	var out []Status
	for harness, latest := range newest {
		v := latest
		if run, ok := newestRun[harness]; ok {
			v = run
		}
		b := build{harness, v}
		s := Status{Harness: harness, Name: harnessName(harness), Version: v, Checks: len(checks[b]), Failed: failed[b]}
		if latest != v {
			s.Untested = latest
			s.UntestedNew = slices.ContainsFunc(rs, func(r Release) bool { return r.Harness == harness && r.Version == latest })
		}
		if s.Checks == 0 || s.Untested != "" {
			s.Why = why[build{harness, latest}]
		}
		for _, c := range compat {
			if c.Harness == harness && c.Version == v {
				s.Regressed = s.Regressed || c.From == "pass" && c.To == "fail"
			}
		}
		var before []FailedCheck
		for _, e := range hist {
			if e.Harness == harness && e.Version == v && e.Result == "fail" {
				before = append(before, FailedCheck{Capability: e.Capability, Platform: e.Platform})
			}
		}
		s.Fixed = len(s.Failed) == 0 && len(before) > 0 && !slices.ContainsFunc(before, func(c FailedCheck) bool { return !passed[b][c] })
		slices.SortFunc(s.Failed, func(x, y FailedCheck) int {
			return cmp.Or(strings.Compare(x.Capability, y.Capability), strings.Compare(x.Platform, y.Platform))
		})
		if i := slices.IndexFunc(rs, func(r Release) bool { return r.Harness == harness && r.Version == v }); i >= 0 {
			s.Release = &rs[i]
		}
		for f := range failed {
			if f.harness == harness && f.version != v && !slices.Contains(s.OlderFailed, f.version) {
				s.OlderFailed = append(s.OlderFailed, f.version)
			}
		}
		slices.SortFunc(s.OlderFailed, compareVersions)
		for _, r := range rs {
			switch {
			case r.Harness != harness || r.Version == v || r.Version == s.Untested || slices.Contains(s.OlderFailed, r.Version):
			case len(checks[build{harness, r.Version}]) > 0:
				s.AlsoNew = append(s.AlsoNew, r.Version)
			default:
				s.AlsoUnchecked = append(s.AlsoUnchecked, r.Version)
			}
		}
		slices.SortFunc(s.AlsoNew, compareVersions)
		slices.SortFunc(s.AlsoUnchecked, compareVersions)
		out = append(out, s)
	}
	rank := func(s Status) int {
		switch {
		case len(s.Failed) > 0:
			return 0
		case s.Checks == 0:
			return 1
		}
		return 2
	}
	slices.SortFunc(out, func(a, b Status) int { return cmp.Or(rank(a)-rank(b), strings.Compare(a.Name, b.Name)) })
	return out
}

func (s Status) line(strong func(string) string) string {
	mark, verdict := "✅", fmt.Sprintf(": passes all %d checks", s.Checks)
	if s.Checks == 1 {
		verdict = ": passes its 1 check"
	}
	switch {
	case s.Checks == 0 && s.Why != "":
		mark, verdict = "⚪", ": not tested, "+s.Why
	case s.Checks == 0:
		mark, verdict = "⚪", ": no checks ran"
	case len(s.Failed) > 0:
		mark = "❌"
		verdict = fmt.Sprintf(": fails %d of %s: %s", len(s.Failed), plural(s.Checks, "check"), strings.Join(failedNames(s.Failed), "; "))
		if s.Regressed {
			verdict += " · newly failing, passed before"
		}
	case s.Fixed:
		verdict += " · fixed, failed before"
	}
	build := strong(s.Name + " " + s.Version)
	if r := s.Release; r != nil {
		switch {
		case r.Previous != "" && r.Compare != "":
			build += " · new (was " + r.Previous + ", " + link(r.Compare, "diff") + ")"
		case r.Previous != "":
			build += " · new (was " + r.Previous + ")"
		default:
			build += " · new"
		}
	}
	line := mark + " " + build + verdict
	if s.Untested != "" {
		line += " · " + s.Untested
		if s.UntestedNew {
			line += " (new)"
		}
		if s.Why != "" {
			line += " not tested, " + s.Why
		} else {
			line += " ran no checks"
		}
	}
	if len(s.OlderFailed) > 0 {
		line += " · older builds failing: " + strings.Join(s.OlderFailed, ", ")
	}
	if len(s.AlsoNew) > 0 {
		line += " · also new tonight, failing nothing: " + strings.Join(s.AlsoNew, ", ")
	}
	if len(s.AlsoUnchecked) > 0 {
		line += " · also new tonight, no checks ran: " + strings.Join(s.AlsoUnchecked, ", ")
	}
	return line
}

func failedNames(failed []FailedCheck) []string {
	short := map[string][]string{}
	for _, c := range failed {
		if s := platformShort(c.Platform); !slices.Contains(short[s], c.Platform) {
			short[s] = append(short[s], c.Platform)
		}
	}
	var names []string
	for _, c := range failed {
		where := platformShort(c.Platform)
		if len(short[where]) > 1 {
			where = c.Platform
		}
		names = append(names, capabilityLabel(c.Capability)+" ("+where+")")
	}
	if len(names) > 3 {
		names = append(names[:3], fmt.Sprintf("+%d more", len(names)-3))
	}
	return names
}

func (d Drift) statusLines(strong func(string) string) []string {
	var out []string
	for _, s := range d.Status {
		out = append(out, s.line(strong))
	}
	return out
}

func (d Drift) newFields() string {
	var parts []string
	for _, h := range d.Harnesses {
		var keys []string
		for _, c := range h.Withheld {
			if k := "`" + c.Key + "`"; !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		if len(keys) > maxListed {
			keys = append(keys[:maxListed], fmt.Sprintf("and %d more", len(keys)-maxListed))
		}
		if len(keys) > 0 {
			parts = append(parts, h.Name+": "+strings.Join(keys, ", "))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "New fields, withheld until classified: " + strings.Join(parts, "; ") + "."
}

type MetKey struct {
	Harness string `json:"harness,omitempty"`
	Key     string `json:"key"`
}

var censusOf = map[string][]string{"t3": {"claude", "codex"}, "claude-desktop": {"claude"}, "codex-desktop": {"codex"}}

func unclassified(met map[MetKey]bool, hs []HarnessDrift) []MetKey {
	withheld := func(h HarnessDrift, key string) bool {
		return slices.ContainsFunc(slices.Concat(h.Withheld, h.StillWithheld), func(c FieldChange) bool {
			if c.Surface == "resource" {
				return "resource/"+c.Key == key
			}
			return c.Key == key
		})
	}
	var out []MetKey
	for m := range met {
		says := func(h HarnessDrift) bool {
			return m.Harness == "" || h.Harness == m.Harness || slices.Contains(censusOf[m.Harness], h.Harness)
		}
		if !slices.ContainsFunc(hs, func(h HarnessDrift) bool { return says(h) && withheld(h, m.Key) }) {
			out = append(out, m)
		}
	}
	unsaid := func(m MetKey) int {
		if m.Harness == "" {
			return 1
		}
		return 0
	}
	slices.SortFunc(out, func(a, b MetKey) int {
		return cmp.Or(unsaid(a)-unsaid(b), strings.Compare(a.Harness, b.Harness), strings.Compare(a.Key, b.Key))
	})
	return out
}

func (d Drift) metUnclassified() string {
	if len(d.Unclassified) == 0 {
		return ""
	}
	var parts []string
	for i := 0; i < len(d.Unclassified); {
		h := d.Unclassified[i].Harness
		var keys []string
		for ; i < len(d.Unclassified) && d.Unclassified[i].Harness == h; i++ {
			k := d.Unclassified[i].Key
			if !strings.HasPrefix(k, "(") {
				k = "`" + k + "`"
			}
			keys = append(keys, k)
		}
		if len(keys) > maxListed {
			keys = append(keys[:maxListed], fmt.Sprintf("and %d more", len(keys)-maxListed))
		}
		name := "other scenarios"
		if h != "" {
			name = harnessName(h)
		}
		parts = append(parts, name+": "+strings.Join(keys, ", "))
	}
	return "Unclassified keys the checks met, withheld until classified: " + strings.Join(parts, "; ") + "."
}

func (d Drift) summary() string {
	failing, untested := 0, 0
	for _, s := range d.Status {
		switch {
		case len(s.Failed) > 0:
			failing++
		case s.Checks == 0:
			untested++
		}
	}
	harnesses := func(n int) string {
		if n == 1 {
			return "1 harness"
		}
		return fmt.Sprintf("%d harnesses", n)
	}
	switch {
	case len(d.Status) == 0:
		return "Harness drift: no harness was tested tonight"
	case untested == len(d.Status):
		return "Harness drift: no harness ran its checks tonight"
	case failing > 0 && untested > 0:
		return "Harness drift: " + harnesses(failing) + " not sending what terma expects, " + harnesses(untested) + " ran no checks"
	case failing > 0:
		return "Harness drift: " + harnesses(failing) + " not sending what terma expects"
	case untested > 0:
		return "Harness drift: " + harnesses(untested) + " ran no checks; the rest send what terma expects"
	}
	return "Harness drift: every harness sends what terma expects"
}
