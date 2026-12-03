package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

const maxRecent = 200

const probeParallel = 4

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type published struct {
	snaps     map[string]*Snapshot
	timelines map[string]*Timeline
	notes     map[string]*Notes
	recent    []RecentEvent
	vendors   map[string]bool
}

func readPublished(out string) (*published, error) {
	p := &published{snaps: map[string]*Snapshot{}, timelines: map[string]*Timeline{}, notes: map[string]*Notes{}, vendors: map[string]bool{}}
	var idx Index
	if err := readOptional(filepath.Join(out, "index.json"), &idx); err != nil {
		return nil, err
	}
	for _, e := range idx.Models {
		if !validID.MatchString(e.ID) {
			continue
		}
		var s Snapshot
		if err := readOptional(filepath.Join(out, e.ID, "snapshot.json"), &s); err != nil {
			return nil, err
		}
		if s.ID == "" {
			continue
		}
		normalizeFacts(s.Facts)
		for _, vals := range s.Provenance {
			normalizeFacts(vals)
		}
		p.snaps[s.ID] = &s
		p.vendors[s.Vendor] = true
		t, err := readTimelineFiles(filepath.Join(out, e.ID))
		if err != nil {
			return nil, err
		}
		p.timelines[s.ID] = t
		var n Notes
		if err := readOptional(filepath.Join(out, e.ID, "notes.json"), &n); err != nil {
			return nil, err
		}
		p.notes[s.ID] = &n
	}
	var r Recent
	if err := readOptional(filepath.Join(out, "recent.json"), &r); err != nil {
		return nil, err
	}
	p.recent = r.Events
	return p, nil
}

func normalizeFacts(f map[string]any) {
	for k, v := range f {
		switch x := v.(type) {
		case float64:
			f[k] = int64(x)
		case []any:
			ss := make([]string, 0, len(x))
			for _, e := range x {
				ss = append(ss, fmt.Sprint(e))
			}
			f[k] = ss
		case map[string]any:
			m := map[string]string{}
			for a, b := range x {
				m[a] = fmt.Sprint(b)
			}
			f[k] = m
		}
	}
}

type result struct {
	snaps    map[string]*Snapshot
	notes    map[string]*Notes
	new      []string
	vendored map[string]bool
	observed []string
}

func publish(out string, r *run, prev *published, uses map[string][]HarnessUse, changelogs map[string][]ChangelogEntry,
	probe func(*Snapshot) *Probes) (*result, error) {
	ids := followed(r, prev.snaps)
	vendorOf := map[string]string{}
	for _, o := range r.obs {
		if o.listed {
			vendorOf[o.id] = o.vendor
		}
	}
	for id, s := range prev.snaps {
		if _, ok := vendorOf[id]; !ok {
			vendorOf[id] = s.Vendor
		}
	}
	snaps := map[string]*Snapshot{}
	for id, listed := range ids {
		if !validID.MatchString(id) {
			continue
		}
		s := assemble(id, vendorOf[id], r, prev.snaps[id], listed)
		s.Harnesses = usesFor(uses, s)
		snaps[id] = s
	}
	var observed []string
	if probe != nil {
		var todo []*Snapshot
		for _, id := range sortedKeys(snaps) {
			s := snaps[id]
			if st, _ := s.Facts[factStatus].(string); s.Listed && st != "retired" {
				todo = append(todo, s)
			}
		}
		probed := make([]*Probes, len(todo))
		var wg sync.WaitGroup
		sem := make(chan struct{}, probeParallel)
		var mu sync.Mutex
		refused := map[string]string{}
		for i, s := range todo {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				mu.Lock()
				_, skip := refused[s.Vendor]
				mu.Unlock()
				if skip {
					return
				}
				p := probe(s)
				if p != nil && p.keyRefused {
					mu.Lock()
					refused[s.Vendor] = strings.Join(p.Errors, "; ")
					mu.Unlock()
				}
				probed[i] = p
			})
		}
		wg.Wait()
		keyWide(todo, probed)
		for _, v := range sortedKeys(refused) {
			fmt.Printf("::warning::%s refused the reference's key, its models not probed this run: %s\n", v, refused[v])
		}
		for i, p := range probed {
			if p != nil && !p.unanswered["baseline"] && !p.keyRefused {
				observed = append(observed, todo[i].ID)
			}
		}
		for i, s := range todo {
			p := probed[i]
			if p == nil {
				continue
			}
			if s.API == nil {
				s.API = &API{}
			}
			p.At = r.now
			for _, e := range p.Errors {
				fmt.Fprintf(os.Stderr, "modelref: %s: not observed: %s\n", s.ID, e)
			}
			p = keepUnobserved(s.API.Probes, p)
			s.API.Probes = p
		}
	}
	tokenizerLike(snaps)
	pred, succ := lineage(snaps)
	names := harnessNames(uses)
	res := &result{snaps: snaps, notes: map[string]*Notes{}, vendored: prev.vendors, observed: observed}
	recent := prev.recent
	var entries []Entry
	for _, id := range sortedKeys(snaps) {
		s := snaps[id]
		tl := prev.timelines[id]
		if tl == nil {
			tl = &Timeline{SchemaVersion: schemaVersion, ID: id, Steps: []Step{}}
		}
		var step *Step
		if old := prev.snaps[id]; old == nil {
			step = &Step{At: r.now, Event: "listed", Changes: []refdiff.Change{}}
			res.new = append(res.new, id)
		} else if changes := compare(view(old), view(s), names); len(changes) > 0 {
			ev := "changed"
			if old.Listed && !s.Listed {
				ev = "unlisted"
			} else if !old.Listed && s.Listed {
				ev = "listed"
			}
			step = &Step{At: r.now, Event: ev, Changes: changes}
		}
		if step != nil {
			tl.Steps = append([]Step{*step}, tl.Steps...)
			if !incidental(step.Changes) {
				recent = append([]RecentEvent{{At: r.now, Model: id, Vendor: s.Vendor, Name: s.Name, Event: step.Event,
					Changes: len(step.Changes), Highlights: highlights(step.Changes, 3)}}, recent...)
			}
		}
		var named []ChangelogEntry
		if log, ok := changelogs[s.Vendor]; ok {
			named = mentions(log, s.ID, s.Name)
		} else if old := prev.notes[id]; old != nil && old.Changelog != nil {
			named = old.Changelog
		} else {
			named = []ChangelogEntry{}
		}
		n := notes(s, snaps[pred[id]], named, names)
		res.notes[id] = n
		dir := filepath.Join(out, id)
		for name, v := range map[string]any{"snapshot.json": s, "notes.json": n} {
			if err := writeJSON(filepath.Join(dir, name), v); err != nil {
				return nil, err
			}
		}
		if err := writeTimelineFiles(dir, *tl, timelineSteps); err != nil {
			return nil, err
		}
		entries = append(entries, entry(s, tl, pred[id], succ[id]))
	}
	sort.SliceStable(entries, func(i, j int) bool {
		ri, rj := deref(entries[i].ReleasedAt), deref(entries[j].ReleasedAt)
		if ri != rj {
			return ri > rj
		}
		return entries[i].ID < entries[j].ID
	})
	var vs []VendorInfo
	for _, v := range vendors {
		n := 0
		for _, e := range entries {
			if e.Vendor == v.id {
				n++
			}
		}
		vs = append(vs, VendorInfo{ID: v.id, Name: v.name, Docs: v.docsURL, Changelog: v.changelogURL, Models: n})
	}
	if len(recent) > maxRecent {
		recent = recent[:maxRecent]
	}
	asOf := time.Time{}
	for _, e := range entries {
		if e.LastChange != nil && e.LastChange.At.After(asOf) {
			asOf = e.LastChange.At
		}
	}
	if len(recent) > 0 && recent[0].At.After(asOf) {
		asOf = recent[0].At
	}
	if err := writeJSON(filepath.Join(out, "index.json"), Index{SchemaVersion: schemaVersion, GeneratedAt: asOf, Vendors: vs, Models: entries}); err != nil {
		return nil, err
	}
	if err := writeJSON(filepath.Join(out, "recent.json"), Recent{SchemaVersion: schemaVersion, GeneratedAt: asOf, Events: recent}); err != nil {
		return nil, err
	}
	return res, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func keyWide(todo []*Snapshot, probed []*Probes) (dropped int) {
	type count struct{ probed, unavailable int }
	by := map[string]*count{}
	for i, s := range todo {
		if probed[i] == nil {
			continue
		}
		c := by[s.Vendor]
		if c == nil {
			c = &count{}
			by[s.Vendor] = c
		}
		c.probed++
		if probed[i].Unavailable != "" {
			c.unavailable++
		}
	}
	for i, s := range todo {
		if c := by[s.Vendor]; probed[i] != nil && c.probed >= 2 && c.unavailable == c.probed {
			fmt.Fprintf(os.Stderr, "modelref: %s: every model refused (%s): the key's doing; probes kept\n", s.Vendor, probed[i].Unavailable)
			probed[i] = nil
			dropped++
		}
	}
	return dropped
}

func incidental(changes []refdiff.Change) bool {
	for _, c := range changes {
		if c.Category != "docs" && !(len(c.Path) >= 2 && c.Path[0] == "api" && c.Path[1] == "tokenizer_like") {
			return false
		}
	}
	return len(changes) > 0
}

const timelineSteps = 25

func readTimelineFiles(dir string) (*Timeline, error) {
	var t Timeline
	if err := readOptional(filepath.Join(dir, "timeline.json"), &t); err != nil {
		return nil, err
	}
	for i := len(t.Archives) - 1; i >= 0; i-- {
		var a Timeline
		if err := readOptional(filepath.Join(dir, t.Archives[i].File), &a); err != nil {
			return nil, err
		}
		t.Steps = append(t.Steps, a.Steps...)
	}
	t.Archives = nil
	return &t, nil
}

func writeTimelineFiles(dir string, t Timeline, per int) error {
	head, older := t, []Step(nil)
	if len(t.Steps) > per {
		head.Steps, older = t.Steps[:per], slices.Clone(t.Steps[per:])
	}
	head.Archives = nil
	slices.Reverse(older)
	n := 0
	for len(older) > 0 {
		n++
		chunk := older[:min(per, len(older))]
		older = older[len(chunk):]
		steps := slices.Clone(chunk)
		slices.Reverse(steps)
		name := fmt.Sprintf("timeline-%d.json", n)
		head.Archives = append(head.Archives, TimelineArchive{File: name, First: chunk[0].At, Last: chunk[len(chunk)-1].At, Steps: len(chunk)})
		if err := writeJSON(filepath.Join(dir, name), Timeline{SchemaVersion: t.SchemaVersion, ID: t.ID, Steps: steps}); err != nil {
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

func notes(s, before *Snapshot, named []ChangelogEntry, names map[string]string) *Notes {
	n := &Notes{SchemaVersion: schemaVersion, ID: s.ID, Changelog: named,
		Changes: []refdiff.Change{}, Highlights: []string{}}
	if p, ok := s.Docs["whats_new"]; ok {
		n.WhatsNew = &p
	}
	n.VendorHighlights = vendorHighlights(n.WhatsNew, launch(n.Changelog), 5)
	if before == nil {
		return n
	}
	n.Predecessor = &before.ID
	for _, c := range compare(noteView(before), noteView(s), names) {
		if c.Category == "facts" && len(c.Path) == 2 && c.Op != "changed" {
			continue
		}
		if c.Title = noteTitle(c, before); c.Title != "" {
			n.Changes = append(n.Changes, c)
		}
	}
	n.Highlights = highlights(n.Changes, 5)
	if pct, ok := tokenRatio(before, s); ok && (pct >= 1 || pct <= -1) {
		more := "more"
		if pct < 0 {
			more, pct = "fewer", -pct
		}
		n.Highlights = append([]string{fmt.Sprintf("Counts %.0f%% %s tokens than %s for the same text", pct, more, before.Name)}, n.Highlights...)
	}
	return n
}

func launch(entries []ChangelogEntry) []ChangelogEntry {
	oldest := ""
	for _, e := range entries {
		if oldest == "" || e.Date < oldest {
			oldest = e.Date
		}
	}
	var out []ChangelogEntry
	for _, e := range entries {
		if e.Date == oldest {
			out = append(out, e)
		}
	}
	return out
}

func noteTitle(c refdiff.Change, before *Snapshot) string {
	p := c.Path
	if c.Category == "api" && len(p) == 5 && p[2] == "params" && p[4] == "accepted" {
		if c.After == true {
			return "Accepts " + p[3] + " (" + before.Name + " rejects it)"
		}
		return "Rejects " + p[3] + " (" + before.Name + " accepts it)"
	}
	if c.Category == "api" && len(p) >= 4 && p[2] == "params" {
		return ""
	}
	return title(c, nil)
}

func highlights(changes []refdiff.Change, n int) []string {
	rank := func(c refdiff.Change) int {
		r := map[string]int{"breaking": 0, "notable": 10, "informational": 20}[c.Impact]
		r += map[string]int{"listed": 0, "facts": 1, "api": 2, "harnesses": 3, "docs": 4}[c.Category]
		return r
	}
	sorted := slices.Clone(changes)
	sort.SliceStable(sorted, func(i, j int) bool { return rank(sorted[i]) < rank(sorted[j]) })
	out := []string{}
	for _, c := range sorted {
		if len(out) == n {
			break
		}
		if c.Title != "" && !slices.Contains(out, c.Title) {
			out = append(out, c.Title)
		}
	}
	return out
}

func entry(s *Snapshot, tl *Timeline, pred, succ string) Entry {
	e := Entry{ID: s.ID, Vendor: s.Vendor, Name: s.Name, Family: s.Family, FirstSeen: s.FirstSeen, Harnesses: []string{},
		Probed: s.API != nil && s.API.Probes != nil && s.API.Probes.Unavailable == ""}
	if v, ok := s.Facts[factStatus].(string); ok {
		e.Status = &v
	}
	if !s.Listed {
		v := "unlisted"
		e.Status = &v
	}
	if v, ok := s.Facts[factReleasedAt].(string); ok {
		e.ReleasedAt = &v
	}
	if v, ok := s.Facts[factContextWindow].(int64); ok {
		e.ContextWindow = &v
	}
	if v, ok := s.Facts[factMaxOutput].(int64); ok {
		e.MaxOutput = &v
	}
	if v, ok := s.Facts[factKnowledgeCutoff].(string); ok {
		e.KnowledgeCutoff = &v
	}
	if v, ok := s.Facts[factReasoning].(bool); ok {
		e.Reasoning = &v
	}
	if pred != "" {
		e.Predecessor = &pred
	}
	if succ != "" {
		e.Successor = &succ
	}
	for _, u := range s.Harnesses {
		if u.Current && !slices.Contains(e.Harnesses, u.Harness) {
			e.Harnesses = append(e.Harnesses, u.Harness)
		}
	}
	for _, st := range tl.Steps {
		if st.Event != "listed" || len(st.Changes) > 0 {
			e.LastChange = &LastChange{At: st.At, Changes: len(st.Changes)}
			break
		}
	}
	return e
}

func harnessNames(uses map[string][]HarnessUse) map[string]string {
	names := map[string]string{}
	for _, list := range uses {
		for _, u := range list {
			names[u.Harness] = u.Name
		}
	}
	return names
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

func readOptional(path string, v any) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
