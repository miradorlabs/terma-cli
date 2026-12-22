package main

import (
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

type obsIndex struct {
	byKey   map[string][]observation
	stale   map[string][]observation
	hasPair map[string]bool
}

type run struct {
	now    time.Time
	obs    []observation
	read   map[string]bool
	wanted map[string]bool
	keyed  map[string]bool
	failed map[string]string
	idx    *obsIndex
	idxLen int
}

func (r *run) covers(vendor string) bool { return len(r.wanted) == 0 || r.wanted[vendor] }

func (r *run) index() *obsIndex {
	if r.idx != nil && r.idxLen == len(r.obs) {
		return r.idx
	}
	idx := &obsIndex{
		byKey:   map[string][]observation{},
		stale:   map[string][]observation{},
		hasPair: map[string]bool{},
	}
	for _, o := range r.obs {
		if o.stale {
			idx.stale[o.vendor] = append(idx.stale[o.vendor], o)
			continue
		}
		k := o.vendor + "/" + norm(o.id)
		idx.byKey[k] = append(idx.byKey[k], o)
		idx.hasPair[o.source+"/"+o.vendor] = true
	}
	r.idx, r.idxLen = idx, len(r.obs)
	return idx
}

func (r *run) readFor(src, vendorID string) bool {
	if !r.read[src] || !r.covers(vendorID) {
		return false
	}
	if isCatalog(src) {
		return r.index().hasPair[src+"/"+vendorID]
	}
	return true
}

type followedModel struct {
	vendor string
	listed bool
}

func followed(r *run, prev map[string]*Snapshot) map[string]followedModel {
	canonByNorm := map[string]string{}
	for _, id := range sortedKeys(prev) {
		s := prev[id]
		nk := s.Vendor + "/" + norm(id)
		if _, ok := canonByNorm[nk]; !ok {
			canonByNorm[nk] = id
		}
	}
	obs := slices.Clone(r.obs)
	sort.SliceStable(obs, func(i, j int) bool {
		ri, rj := sourceRank(obs[i].source), sourceRank(obs[j].source)
		if ri != rj {
			return ri < rj
		}
		if obs[i].id != obs[j].id {
			return obs[i].id < obs[j].id
		}
		return obs[i].vendor < obs[j].vendor
	})
	out := map[string]followedModel{}
	for _, o := range obs {
		if !o.listed || o.stale || !r.covers(o.vendor) {
			continue
		}
		id := o.id
		nk := o.vendor + "/" + norm(id)
		if canon, ok := canonByNorm[nk]; ok {
			id = canon
		} else {
			canonByNorm[nk] = id
		}
		if _, ok := out[id]; !ok {
			out[id] = followedModel{vendor: o.vendor, listed: true}
		}
	}
	for id, s := range prev {
		if _, ok := out[id]; ok {
			continue
		}
		if s.Listed && stalePage(r, s) != "" {
			out[id] = followedModel{vendor: s.Vendor, listed: true}
			continue
		}
		listers, unread, keyless := 0, 0, 0
		for src := range s.Sources {
			if !listsModels(src, s.Vendor) {
				continue
			}
			if src == s.Vendor+"-api" && !r.keyed[s.Vendor] {
				keyless++
				continue
			}
			listers++
			if !r.readFor(src, s.Vendor) {
				unread++
			}
		}
		out[id] = followedModel{vendor: s.Vendor, listed: s.Listed && (listers == 0 && keyless == 0 || unread > 0)}
	}
	return out
}

func stalePage(r *run, s *Snapshot) string {
	if !r.covers(s.Vendor) {
		return ""
	}
	for _, o := range r.index().stale[s.Vendor] {
		if s.Sources[o.source] == o.url {
			return o.source
		}
	}
	return ""
}

func listsModels(src, vendorID string) bool {
	v := vendorByID(vendorID)
	if v == nil {
		return false
	}
	if v.catalogLists {
		return isCatalog(src)
	}
	return src == v.id+"-docs" || src == v.id+"-api" && v.apiLists
}

func assemble(id, vendorID string, r *run, prev *Snapshot, listed bool) *Snapshot {
	s := &Snapshot{SchemaVersion: schemaVersion, ID: id, Vendor: vendorID, FirstSeen: r.now, Listed: listed,
		Facts: map[string]any{}, Provenance: map[string]map[string]any{}, Sources: map[string]string{},
		Docs: map[string]Page{}, Harnesses: []HarnessUse{}, Disagreements: []string{}}
	if prev != nil {
		s.FirstSeen = prev.FirstSeen
	}
	bySource := map[string]map[string]any{}
	key, undated := norm(id), norm(reDateSuffix.ReplaceAllString(id, ""))
	staleFor := map[string]bool{}
	if prev != nil {
		if src := stalePage(r, prev); src != "" {
			staleFor[src] = true
		}
	}
	if r.covers(vendorID) {
		idx := r.index()
		exactObs := idx.byKey[vendorID+"/"+key]
		exact := map[string]bool{}
		for _, o := range exactObs {
			exact[o.source] = true
		}
		apply := func(o observation) {
			if staleFor[o.source] {
				return
			}
			f := bySource[o.source]
			if f == nil {
				f = map[string]any{}
				bySource[o.source] = f
			}
			for k, v := range o.facts {
				if _, ok := f[k]; !ok {
					f[k] = v
				}
			}
			if _, ok := s.Sources[o.source]; !ok {
				s.Sources[o.source] = o.url
			}
			for name, p := range o.docs {
				s.Docs[name] = p
			}
			if o.listing != nil {
				if s.API == nil {
					s.API = &API{}
				}
				s.API.Listing = o.listing
			}
		}
		for _, o := range exactObs {
			apply(o)
		}
		if undated != key {
			for _, o := range idx.byKey[vendorID+"/"+undated] {
				if !o.listed && !exact[o.source] {
					apply(o)
				}
			}
		}
	}
	if prev != nil {
		for src, url := range prev.Sources {
			if r.readFor(src, vendorID) && !staleFor[src] {
				continue
			}
			s.Sources[src] = url
			for fact, vals := range prev.Provenance {
				if v, ok := vals[src]; ok {
					if bySource[src] == nil {
						bySource[src] = map[string]any{}
					}
					bySource[src][fact] = v
				}
			}
			if strings.HasSuffix(src, "-docs") {
				for name, p := range prev.Docs {
					if _, ok := s.Docs[name]; !ok {
						s.Docs[name] = p
					}
				}
			}
			if strings.HasSuffix(src, "-api") && prev.API != nil && prev.API.Listing != nil {
				if s.API == nil {
					s.API = &API{}
				}
				s.API.Listing = prev.API.Listing
			}
		}
		if prev.API != nil && prev.API.Probes != nil {
			if s.API == nil {
				s.API = &API{}
			}
			kept := *prev.API.Probes
			kept.TokenizerLike = slices.Clone(kept.TokenizerLike)
			s.API.Probes = &kept
		}
	}
	sources := make([]string, 0, len(bySource))
	for src := range bySource {
		sources = append(sources, src)
	}
	sort.Slice(sources, func(i, j int) bool {
		if a, b := sourceRank(sources[i]), sourceRank(sources[j]); a != b {
			return a < b
		}
		return sources[i] < sources[j]
	})
	for _, src := range sources {
		for fact, v := range bySource[src] {
			if s.Provenance[fact] == nil {
				s.Provenance[fact] = map[string]any{}
			}
			s.Provenance[fact][src] = v
			if _, ok := s.Facts[fact]; !ok {
				s.Facts[fact] = v
			}
		}
	}
	for _, fact := range factOrder {
		if disagree(s.Provenance[fact]) {
			s.Disagreements = append(s.Disagreements, fact)
		}
	}
	s.Name = id
	if n, ok := s.Facts[factName].(string); ok {
		s.Name = n
	}
	s.Family = family(id)
	return s
}

func disagree(vals map[string]any) bool {
	var seen []any
	for _, v := range vals {
		switch v.(type) {
		case []string, map[string]string, []any, map[string]any:
			return false
		}
		for _, w := range seen {
			if !agree(v, w) {
				return true
			}
		}
		seen = append(seen, v)
	}
	return false
}

func agree(a, b any) bool {
	if x, ok := num(a); ok {
		if y, ok := num(b); ok {
			if x == y {
				return true
			}
			round := math.Mod(x, 1000) == 0 || math.Mod(y, 1000) == 0
			return round && math.Abs(x-y) <= 0.05*math.Max(x, y)
		}
	}
	if x, ok := a.(string); ok {
		if y, ok := b.(string); ok {
			if isoDate(x) != "" && isoDate(y) != "" {
				return strings.HasPrefix(x, y) || strings.HasPrefix(y, x)
			}
			return strings.EqualFold(x, y)
		}
	}
	return reflect.DeepEqual(a, b)
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

func family(id string) string {
	var keep []string
	for _, t := range strings.Split(strings.ToLower(id), "-") {
		if versionToken(t) || qualifier[t] {
			continue
		}
		keep = append(keep, t)
	}
	if len(keep) == 0 {
		return id
	}
	return strings.Join(keep, "-")
}

var qualifier = map[string]bool{"preview": true, "latest": true, "exp": true, "experimental": true}

func versionToken(t string) bool {
	if t == "" {
		return false
	}
	for _, c := range t {
		if (c < '0' || c > '9') && c != '.' {
			return false
		}
	}
	return true
}

func version(id string) []int {
	var out []int
	for _, t := range strings.Split(id, "-") {
		if !versionToken(t) || len(t) >= 4 && !strings.Contains(t, ".") {
			continue
		}
		for p := range strings.SplitSeq(t, ".") {
			n := 0
			for _, c := range p {
				n = n*10 + int(c-'0')
			}
			out = append(out, n)
		}
	}
	return out
}

func lineage(snaps map[string]*Snapshot) (pred, succ map[string]string) {
	pred, succ = map[string]string{}, map[string]string{}
	byFamily := map[string][]*Snapshot{}
	for _, s := range snaps {
		if len(version(s.ID)) > 0 {
			byFamily[s.Vendor+"/"+s.Family] = append(byFamily[s.Vendor+"/"+s.Family], s)
		}
	}
	for _, list := range byFamily {
		sort.Slice(list, func(i, j int) bool { return older(list[i], list[j]) })
		for i := 1; i < len(list); i++ {
			pred[list[i].ID] = list[i-1].ID
			succ[list[i-1].ID] = list[i].ID
		}
	}
	return pred, succ
}

func older(a, b *Snapshot) bool {
	if c := slices.Compare(version(a.ID), version(b.ID)); c != 0 {
		return c < 0
	}
	ra, _ := a.Facts[factReleasedAt].(string)
	rb, _ := b.Facts[factReleasedAt].(string)
	if ra != rb {
		return ra < rb
	}
	return a.ID < b.ID
}
