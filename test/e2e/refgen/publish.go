package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/refdiff"
	"github.com/miradorlabs/terma-cli/e2e/sourcelink"
)

type options struct {
	fetch   bool
	linker  linker
	site    string
	lineage func(harness string) lineageSourcer
}

type linker interface {
	link(harness, from, to string, c *Change) *SourceNote
}

type published struct {
	snapshots  map[string]map[string]*Snapshot
	diffs      map[string]map[string]*Diff
	versions   map[string]map[string]VersionEntry
	changelogs map[string]map[string]ChangelogNote
	rescrubbed map[buildID]bool
}

func checkBuild(id buildID) error {
	if err := e2e.CheckPathName("harness", id.harness); err != nil {
		return err
	}
	return e2e.CheckPathName(id.harness+" version", id.version)
}

func load(dir string) (published, error) {
	p := published{snapshots: map[string]map[string]*Snapshot{}, diffs: map[string]map[string]*Diff{}, versions: map[string]map[string]VersionEntry{},
		changelogs: map[string]map[string]ChangelogNote{}, rescrubbed: map[buildID]bool{}}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		h := e.Name()
		p.snapshots[h], p.diffs[h], p.versions[h] = map[string]*Snapshot{}, map[string]*Diff{}, map[string]VersionEntry{}
		files, _ := filepath.Glob(filepath.Join(dir, h, "versions", "*.json"))
		for _, f := range files {
			var s Snapshot
			if err := readJSON(f, &s); err != nil {
				return p, err
			}
			if err := checkBuild(buildID{h, s.Version}); err != nil {
				return p, fmt.Errorf("%s: %w", f, err)
			}
			if s.Prompt != nil && s.SideRequests == nil {
				s.SideRequests = []any{}
			}
			if scrubMachine(&s) {
				p.rescrubbed[buildID{h, s.Version}] = true
			}
			p.snapshots[h][s.Version] = &s
		}
		files, _ = filepath.Glob(filepath.Join(dir, h, "diffs", "*.json"))
		for _, f := range files {
			var d Diff
			if err := readJSON(f, &d); err != nil {
				return p, err
			}
			if d.Changelog != nil {
				b := d.Changelog.Bounded()
				d.Changelog = &b
			}
			p.diffs[h][d.From+".."+d.To] = &d
		}
		var cl Changelogs
		if err := readJSON(filepath.Join(dir, h, "changelog.json"), &cl); err == nil {
			p.changelogs[h] = map[string]ChangelogNote{}
			for v, note := range cl.Versions {
				p.changelogs[h][v] = note.Bounded()
			}
		}
		var hi HarnessIndex
		if err := readJSON(filepath.Join(dir, h, "index.json"), &hi); err == nil {
			for _, v := range hi.Versions {
				p.versions[h][v.Version] = v
			}
		}
	}
	return p, nil
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func writeJSON(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return writeFile(path, buf.Bytes())
}

func writeFile(path string, data []byte) error {
	if !fullRender {
		if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, data) {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func publish(dir string, n night, opt options) ([]Announcement, error) {
	pub, err := load(dir)
	if err != nil {
		return nil, err
	}
	before := map[string]string{}
	partialBefore := map[buildID]bool{}
	for h, byVersion := range pub.snapshots {
		before[h] = newestPublished(byVersion)
		for v, s := range byVersion {
			partialBefore[buildID{h, v}] = s.Capture.Partial
		}
	}
	for _, id := range n.builds() {
		if err := checkBuild(id); err != nil {
			return nil, err
		}
	}
	changed := map[buildID]bool{}
	for _, id := range n.builds() {
		if pub.snapshots[id.harness] == nil {
			pub.snapshots[id.harness] = map[string]*Snapshot{}
		}
		old := pub.snapshots[id.harness][id.version]
		if old == nil && !n.captures(id) {
			continue
		}
		tonight := n.tonight(id)
		merged := merge(old, tonight, n.now)
		attempted := slices.Contains(n.attempted, id)
		if attempted {
			at := n.now
			merged.Capture.AttemptedAt = &at
			if merged.Capture.Attempts == 0 && old != nil {
				merged.Capture.Attempts = 1
			}
			merged.Capture.Attempts++
		}
		unfinished := slices.Contains(n.unfinished, id)
		failed := n.failedScenario(id)
		firstTurn := hasProfileRequests(tonight)
		switch {
		case old != nil && !old.Capture.Partial && (unfinished || failed || attempted && !firstTurn):
		case unfinished:
			markPartial(merged, unfinishedNote)
		case failed, attempted && !firstTurn:
			markPartial(merged, failedNote)
		case attempted && !tonight.Capture.Partial:
			merged.Capture.Partial = false
			merged.Capture.Notes = slices.DeleteFunc(merged.Capture.Notes, isPartialNote)
		}
		if old == nil || !sameSections(old, merged) {
			changed[id] = true
		}
		pub.snapshots[id.harness][id.version] = merged
	}
	for h, byVersion := range pub.snapshots {
		for v, s := range byVersion {
			if changed[buildID{h, v}] {
				continue
			}
			fresh := &Snapshot{Harness: h, Version: v, Binary: s.Binary}
			n.deriveSupport(fresh)
			if fresh.Support != nil && !reflect.DeepEqual(fresh.Support, s.Support) {
				s.Support = fresh.Support
				if s.Capture.Sections == nil {
					s.Capture.Sections = map[string]time.Time{}
				}
				s.Capture.Sections["support"] = n.now
				changed[buildID{h, v}] = true
			}
		}
	}

	var notes changelogs
	var news []Announcement
	var writes []func() error
	var recent []RecentEntry
	index := Index{SchemaVersion: schemaVersion, GeneratedAt: n.now, Harnesses: []HarnessEntry{}}
	for _, h := range sortedHarnesses(pub.snapshots) {
		byVersion := pub.snapshots[h]
		versions := make([]string, 0, len(byVersion))
		for v := range byVersion {
			versions = append(versions, v)
		}
		slices.SortStableFunc(versions, refdiff.VersionCompare)
		meta := metaOf(h)
		var dates map[string]time.Time
		if opt.fetch {
			dates = releaseDates(meta)
		}

		marks := unobservedMarks(versions, byVersion)
		markUnobserved(versions, byVersion)
		markUnobservedEvents(versions, byVersion)
		markUnobservedFilesystem(versions, byVersion)
		for v, was := range marks {
			if unobservedMark(byVersion[v]) != was {
				changed[buildID{h, v}] = true
			}
		}

		if opt.fetch {
			if d := fetchDocs(h, n.now); d != nil {
				for i := len(versions) - 1; i >= 0; i-- {
					if s := byVersion[versions[i]]; s.Config != nil {
						s.Docs = docsOf(s, d)
						break
					}
				}
			}
		}

		diffs := map[string]*Diff{}
		for i := 1; i < len(versions); i++ {
			from, to := versions[i-1], versions[i]
			key := from + ".." + to
			old := pub.diffs[h][key]
			fresh := !changed[buildID{h, from}] && !changed[buildID{h, to}] && !pub.rescrubbed[buildID{h, from}] && !pub.rescrubbed[buildID{h, to}]
			if old != nil && fresh {
				old.Build = refdiff.BuildOf(byVersion[from], byVersion[to])
				diffs[key] = old
				continue
			}
			var note *ChangelogNote
			switch {
			case old != nil && old.Changelog != nil:
				note = old.Changelog
			case opt.fetch:
				note = notes.of(h, to)
			}
			d := refdiff.New(byVersion[from], byVersion[to], note, n.now)
			c := sourcelink.Compare(h, from, to)
			if c == "" {
				c = meta.compare(from, to)
			}
			if c != "" {
				d.Source = &DiffSource{Compare: c}
			}
			for j := range d.Changes {
				if old != nil {
					for _, oc := range old.Changes {
						if oc.ID == d.Changes[j].ID && oc.Source != nil {
							d.Changes[j].Source = oc.Source
						}
					}
				}
				if d.Changes[j].Source == nil && opt.linker != nil {
					d.Changes[j].Source = opt.linker.link(h, from, to, &d.Changes[j])
				}
			}
			diffs[key] = d
		}

		entries := make([]VersionEntry, 0, len(versions))
		for i, v := range versions {
			s := byVersion[v]
			e := VersionEntry{Version: v, CapturedAt: s.CapturedAt, Platforms: platformsOf(s), Support: supportOf(s),
				Categories: map[string]int{}, Impact: map[string]int{"breaking": 0, "degrading": 0, "notable": 0, "informational": 0}, Highlights: []string{},
				Partial: s.Capture.Partial, AttemptedAt: s.Capture.AttemptedAt, Attempts: s.Capture.Attempts}
			var bin binaryView
			view(s.Binary, &bin)
			if bin.Signing != nil {
				e.Signing = bin.Signing.Status.ptr()
			}
			if t, ok := dates[v]; ok {
				e.ReleasedAt = &t
			} else if prev, ok := pub.versions[h][v]; ok {
				e.ReleasedAt = prev.ReleasedAt
			}
			if i > 0 {
				prev := versions[i-1]
				e.Previous = &prev
				d := diffs[prev+".."+v]
				e.Changes, e.Categories, e.Impact, e.Undocumented = d.Summary.Changes, d.Summary.Categories, d.Summary.Impact, d.Summary.Undocumented
				e.Highlights = refdiff.Highlights(d, 3)
				e.Build, e.Note = d.Build, refdiff.ShortNote(d.Changelog)
			}
			entries = append(entries, e)
		}
		for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
			entries[i], entries[j] = entries[j], entries[i]
		}

		entry := HarnessEntry{ID: h, Name: meta.name, Vendor: meta.vendor, Homepage: meta.homepage, Source: meta.source(),
			Changelog: meta.changelog, Latest: versions[len(versions)-1], Support: entries[0].Support, VersionsTracked: len(versions)}
		entry.FirstTracked = firstTracked(entries)
		if len(versions) > 1 {
			from, to := versions[len(versions)-2], versions[len(versions)-1]
			d := diffs[from+".."+to]
			entry.LastChange = &LastChange{From: from, To: to, At: byVersion[to].CapturedAt, ReleasedAt: entries[0].ReleasedAt,
				Changes: d.Summary.Changes, Categories: d.Summary.Categories}
		}
		index.Harnesses = append(index.Harnesses, entry)

		cl := Changelogs{SchemaVersion: schemaVersion, Harness: h, Versions: map[string]ChangelogNote{}}
		for v, note := range pub.changelogs[h] {
			cl.Versions[v] = note
		}
		for _, d := range diffs {
			if d.Changelog != nil {
				cl.Versions[d.To] = *d.Changelog
			}
		}
		if err := machineGuard(h, byVersion, diffs); err != nil {
			return nil, err
		}
		var src lineageSourcer
		if opt.lineage != nil {
			src = opt.lineage(h)
		}
		writes = append(writes, func() error {
			if err := writeHarness(filepath.Join(dir, h), entry, entries, byVersion, diffs, cl); err != nil {
				return err
			}
			return writeLineage(filepath.Join(dir, h), h, versions, byVersion, src)
		})
		completed := func(v string) bool { return partialBefore[buildID{h, v}] }
		news = append(news, n.announce(opt.site, entry, entries, diffs, byVersion, before[h], completed)...)
		for _, e := range entries {
			if e.Previous != nil {
				recent = append(recent, RecentEntry{Harness: h, Name: meta.name, VersionEntry: e})
			}
		}
	}
	for _, write := range writes {
		if err := write(); err != nil {
			return nil, err
		}
	}
	if err := writeJSON(filepath.Join(dir, "recent.json"), recentOf(recent, n.now)); err != nil {
		return nil, err
	}
	return news, writeJSON(filepath.Join(dir, "index.json"), index)
}

const recentLimit = 200

func recentOf(entries []RecentEntry, now time.Time) Recent {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		switch {
		case a.ReleasedAt != nil && b.ReleasedAt != nil:
			return a.ReleasedAt.After(*b.ReleasedAt)
		case a.ReleasedAt != nil || b.ReleasedAt != nil:
			return a.ReleasedAt != nil
		}
		return a.CapturedAt.After(b.CapturedAt)
	})
	if len(entries) > recentLimit {
		entries = entries[:recentLimit]
	}
	if entries == nil {
		entries = []RecentEntry{}
	}
	return Recent{SchemaVersion: schemaVersion, GeneratedAt: now, Versions: entries}
}

func writeHarness(dir string, entry HarnessEntry, entries []VersionEntry, snaps map[string]*Snapshot, diffs map[string]*Diff, cl Changelogs) error {
	for v, s := range snaps {
		if err := writeJSON(filepath.Join(dir, "versions", v+".json"), s); err != nil {
			return err
		}
		if md := promptMarkdown(entry.Name, s); md != "" {
			if err := os.MkdirAll(filepath.Join(dir, "prompts"), 0o755); err != nil {
				return err
			}
			if err := writeFile(filepath.Join(dir, "prompts", v+".md"), []byte(md)); err != nil {
				return err
			}
		}
	}
	existing, _ := filepath.Glob(filepath.Join(dir, "diffs", "*.json"))
	for _, f := range existing {
		if _, ok := diffs[strings.TrimSuffix(filepath.Base(f), ".json")]; !ok {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
	}
	for key, d := range diffs {
		if err := writeJSON(filepath.Join(dir, "diffs", key+".json"), d); err != nil {
			return err
		}
	}
	if err := writeJSON(filepath.Join(dir, "changelog.json"), cl); err != nil {
		return err
	}
	if err := writeTimeline(dir, timelineOf(entry.ID, entries, diffs), timelineSteps); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, "index.json"), HarnessIndex{SchemaVersion: schemaVersion, Harness: entry, Versions: entries})
}

func timelineOf(harness string, entries []VersionEntry, diffs map[string]*Diff) Timeline {
	t := Timeline{SchemaVersion: schemaVersion, Harness: harness, Steps: []TimelineStep{}}
	for _, e := range entries {
		if e.Previous == nil {
			continue
		}
		d := diffs[*e.Previous+".."+e.Version]
		step := TimelineStep{Version: e.Version, Previous: *e.Previous, Changes: make([]TimelineChange, 0, len(d.Changes))}
		for _, c := range d.Changes {
			step.Changes = append(step.Changes, TimelineChange{ID: c.ID, Category: c.Category, Op: c.Op, Title: c.Title, Impact: c.Impact, Documented: c.Documented})
		}
		t.Steps = append(t.Steps, step)
	}
	return t
}

var timelineSteps = 25

func writeTimeline(dir string, t Timeline, per int) error {
	if per < 1 {
		per = 1
	}
	head, older := t, []TimelineStep(nil)
	if len(t.Steps) > per {
		head.Steps, older = t.Steps[:per], t.Steps[per:]
	}
	slices.Reverse(older)
	n := 0
	for len(older) > 0 {
		n++
		chunk := older[:min(per, len(older))]
		older = older[len(chunk):]
		steps := slices.Clone(chunk)
		slices.Reverse(steps)
		name := fmt.Sprintf("timeline-%d.json", n)
		head.Archives = append(head.Archives, TimelineArchive{File: name, First: chunk[0].Version, Last: chunk[len(chunk)-1].Version, Steps: len(chunk)})
		if err := writeJSON(filepath.Join(dir, name), Timeline{SchemaVersion: t.SchemaVersion, Harness: t.Harness, Steps: steps}); err != nil {
			return err
		}
	}
	stale, _ := filepath.Glob(filepath.Join(dir, "timeline-*.json"))
	for _, f := range stale {
		var k int
		if _, err := fmt.Sscanf(filepath.Base(f), "timeline-%d.json", &k); err == nil && k > n {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
	}
	return writeJSON(filepath.Join(dir, "timeline.json"), head)
}

func promptMarkdown(name string, s *Snapshot) string {
	if s.Prompt == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s %s: system prompt\n\nCaptured %s by Terma's Harness Reference. Paths, dates and ids are placeholders.\n",
		name, s.Version, s.CapturedAt.Format("2006-01-02"))
	block := func(heading string, list []promptBlock) {
		for i, b := range list {
			title := heading
			if len(list) > 1 {
				title = fmt.Sprintf("%s %d", heading, i+1)
			}
			fmt.Fprintf(&sb, "\n## %s\n\n%s\n", title, b.Text)
		}
	}
	var p promptView
	view(s.Prompt, &p)
	block("System", p.System)
	block("Injected context", p.Context)
	if p.Interactive != nil {
		block("Interactive session: system", p.Interactive.System)
		block("Interactive session: injected context", p.Interactive.Context)
	}
	return sb.String()
}

func sameSections(a, b *Snapshot) bool {
	at, bt := a.Tree(), b.Tree()
	for _, sec := range sections {
		if !reflect.DeepEqual(at[sec], bt[sec]) {
			return false
		}
	}
	return true
}

type (
	binaryView struct {
		Signing *struct {
			Status jsonString `json:"status"`
		} `json:"signing"`
	}
	promptView struct {
		System      []promptBlock `json:"system"`
		Context     []promptBlock `json:"context"`
		Interactive *struct {
			System  []promptBlock `json:"system"`
			Context []promptBlock `json:"context"`
		} `json:"interactive"`
	}
	promptBlock struct {
		Text string `json:"text"`
	}
	configView struct {
		Source  string                     `json:"source"`
		Options map[string]json.RawMessage `json:"options"`
	}
	telemetryView map[string]struct {
		Events map[string]json.RawMessage `json:"events"`
	}
)

type jsonString struct {
	s  string
	ok bool
}

func (j *jsonString) UnmarshalJSON(data []byte) error {
	j.ok = json.Unmarshal(data, &j.s) == nil && string(data) != "null"
	return nil
}

func (j jsonString) ptr() *string {
	if !j.ok {
		return nil
	}
	s := j.s
	return &s
}

func view(v, out any) {
	if data, err := json.Marshal(v); err == nil {
		_ = json.Unmarshal(data, out)
	}
}

func jsonOf(v any) any {
	data, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(data, &out)
	return out
}

func sortedHarnesses(m map[string]map[string]*Snapshot) []string {
	out := make([]string, 0, len(m))
	for h, vs := range m {
		if len(vs) > 0 {
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out
}

func platformsOf(s *Snapshot) []string {
	seen := map[string]bool{}
	if s.Platform != "" {
		seen[s.Platform] = true
	}
	if s.Support != nil {
		for _, c := range s.Support.Capabilities {
			if c.Platform != "" {
				seen[c.Platform] = true
			}
		}
	}
	for p := range s.Filesystem {
		seen[p] = true
	}
	return sortedKeys(seen)
}

func supportOf(s *Snapshot) string {
	if s.Support != nil {
		return s.Support.Status
	}
	return "untested"
}

func firstTracked(entries []VersionEntry) string {
	var first time.Time
	for _, e := range entries {
		t := e.CapturedAt
		if e.ReleasedAt != nil {
			t = *e.ReleasedAt
		}
		if first.IsZero() || t.Before(first) {
			first = t
		}
	}
	if first.IsZero() {
		return ""
	}
	return first.Format("2006-01-02")
}

func markUnobserved(versions []string, byVersion map[string]*Snapshot) {
	tops := make([]map[string]bool, len(versions))
	approx := make([]bool, len(versions))
	for i, v := range versions {
		cfg := byVersion[v].Config
		var c configView
		view(cfg, &c)
		approx[i] = strings.Contains(c.Source, "minified")
		tops[i] = map[string]bool{}
		for k := range c.Options {
			top, _, _ := strings.Cut(k, ".")
			top, _, _ = strings.Cut(top, "[")
			tops[i][top] = true
		}
		delete(cfg, "unobserved")
	}
	sets := make([]map[string]bool, len(versions))
	for i := range versions {
		if approx[i] {
			sets[i] = tops[i]
		}
	}
	for i, gaps := range missedBetween(sets) {
		if len(tops[i]) > 0 && len(gaps) > 0 {
			byVersion[versions[i]].Config["unobserved"] = gaps
		}
	}
}

func unobservedMarks(versions []string, byVersion map[string]*Snapshot) map[string]string {
	out := make(map[string]string, len(versions))
	for _, v := range versions {
		out[v] = unobservedMark(byVersion[v])
	}
	return out
}

func unobservedMark(s *Snapshot) string {
	marks := map[string]any{}
	if u, ok := s.Config["unobserved"]; ok {
		marks["config"] = u
	}
	tel, _ := s.Network["telemetry"].(map[string]any)
	for ep, raw := range tel {
		if m, ok := raw.(map[string]any); ok && m["unobserved"] != nil {
			marks["telemetry "+ep] = m["unobserved"]
		}
	}
	for plat, raw := range s.Filesystem {
		if m, ok := raw.(map[string]any); ok && m["unobserved"] != nil {
			marks["filesystem "+plat] = m["unobserved"]
		}
	}
	data, _ := json.Marshal(marks)
	return string(data)
}

func missedBetween(sets []map[string]bool) [][]string {
	first, last := map[string]int{}, map[string]int{}
	for i, s := range sets {
		for k := range s {
			if _, seen := first[k]; !seen {
				first[k] = i
			}
			last[k] = i
		}
	}
	keys := make([]string, 0, len(first))
	for k := range first {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([][]string, len(sets))
	for i, s := range sets {
		if s == nil {
			continue
		}
		for _, k := range keys {
			if first[k] < i && last[k] > i && !s[k] {
				out[i] = append(out[i], k)
			}
		}
	}
	return out
}

func markUnobservedEvents(versions []string, byVersion map[string]*Snapshot) {
	type seen = map[string]map[string]bool
	per := make([]seen, len(versions))
	for i, v := range versions {
		per[i] = seen{}
		tel, _ := byVersion[v].Network["telemetry"].(map[string]any)
		for _, raw := range tel {
			if m, ok := raw.(map[string]any); ok {
				delete(m, "unobserved")
			}
		}
		var endpoints telemetryView
		view(tel, &endpoints)
		for ep, e := range endpoints {
			per[i][ep] = map[string]bool{}
			for name := range e.Events {
				per[i][ep][name] = true
			}
		}
	}
	missed := map[string][][]string{}
	for i, v := range versions {
		tel, _ := byVersion[v].Network["telemetry"].(map[string]any)
		for ep, raw := range tel {
			if _, done := missed[ep]; !done {
				sets := make([]map[string]bool, len(versions))
				for j := range versions {
					sets[j] = per[j][ep]
				}
				missed[ep] = missedBetween(sets)
			}
			if gaps := missed[ep][i]; len(gaps) > 0 {
				raw.(map[string]any)["unobserved"] = gaps
			}
		}
	}
}

func markPartial(s *Snapshot, note string) {
	s.Capture.Partial = true
	s.Capture.Notes = append(slices.DeleteFunc(s.Capture.Notes, isPartialNote), note)
}

func isPartialNote(note string) bool { return note == failedNote || note == unfinishedNote }

func (n night) failedScenario(id buildID) bool {
	return slices.ContainsFunc(n.profiles, func(p e2e.Profile) bool { return p.Harness == id.harness && p.Version == id.version && p.Failed }) ||
		slices.ContainsFunc(n.census, func(c CensusRun) bool { return c.Harness == id.harness && c.Version == id.version && c.Failed })
}

func (n night) captures(id buildID) bool {
	if slices.Contains(n.attempted, id) {
		return true
	}
	for _, p := range n.profiles {
		if p.Harness == id.harness && p.Version == id.version {
			return true
		}
	}
	return false
}
