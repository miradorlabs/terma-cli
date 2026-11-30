package main

import (
	"maps"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
)

type Drift struct {
	GeneratedAt  time.Time      `json:"generated_at"`
	Link         string         `json:"link,omitempty"`
	NoCensus     bool           `json:"no_census,omitempty"`
	Missing      []string       `json:"missing,omitempty"`
	Status       []Status       `json:"status,omitempty"`
	Releases     []Release      `json:"releases,omitempty"`
	Harnesses    []HarnessDrift `json:"harnesses"`
	Unclassified []MetKey       `json:"unclassified,omitempty"`
	SourceErrors []string       `json:"source_errors,omitempty"`
	Compat       []CompatChange `json:"compat"`
}

const missingWithin = 7 * 24 * time.Hour

type HarnessDrift struct {
	Harness        string          `json:"harness"`
	Name           string          `json:"name"`
	Version        string          `json:"version"`
	Previous       string          `json:"previous,omitempty"`
	First          bool            `json:"first,omitempty"`
	Partial        bool            `json:"partial,omitempty"`
	Chain          []string        `json:"chain,omitempty"`
	Judged         string          `json:"judged,omitempty"`
	Since          string          `json:"since,omitempty"`
	Earlier        string          `json:"earlier,omitempty"`
	EarlierPartial bool            `json:"earlier_partial,omitempty"`
	Unreached      string          `json:"unreached,omitempty"`
	Surfaces       int             `json:"surfaces,omitempty"`
	Keys           int             `json:"keys,omitempty"`
	NewSurfaces    []SurfaceChange `json:"new_surfaces,omitempty"`
	Added          []FieldChange   `json:"added,omitempty"`
	Removed        []FieldChange   `json:"removed,omitempty"`
	Unseen         []GoneSurface   `json:"unseen,omitempty"`
	Compare        string          `json:"compare,omitempty"`
	Withheld       []FieldChange   `json:"withheld,omitempty"`
	StillWithheld  []FieldChange   `json:"still_withheld,omitempty"`
}

func (h HarnessDrift) changed() bool {
	return h.First || h.Partial || h.Unreached != "" || len(h.NewSurfaces)+len(h.Added)+len(h.Removed)+len(h.Unseen)+len(h.Withheld) > 0
}

type FieldChange struct {
	Surface string      `json:"surface"`
	Key     string      `json:"key"`
	Class   string      `json:"class,omitempty"`
	Kinds   []string    `json:"kinds,omitempty"`
	From    string      `json:"from,omitempty"`
	In      string      `json:"in,omitempty"`
	Back    string      `json:"back,omitempty"`
	Source  *SourceSays `json:"source,omitempty"`
}

type SurfaceChange struct {
	Surface string      `json:"surface"`
	Keys    int         `json:"keys"`
	NewKeys int         `json:"new_keys"`
	From    string      `json:"from,omitempty"`
	Source  *SourceSays `json:"source,omitempty"`
}

type GoneSurface struct {
	Surface string      `json:"surface"`
	In      string      `json:"in,omitempty"`
	Back    string      `json:"back,omitempty"`
	Source  *SourceSays `json:"source,omitempty"`
}

func (d Drift) Quiet() bool {
	if d.NoCensus || len(d.Missing) > 0 || len(d.Compat) > 0 || len(d.Unclassified) > 0 || slices.ContainsFunc(d.Status, func(s Status) bool { return !s.Passed() }) {
		return false
	}
	return !slices.ContainsFunc(d.Harnesses, HarnessDrift.changed)
}

func (h HarnessDrift) lastJudged() string {
	if h.Judged != "" {
		return h.Judged
	}
	return h.Version
}

func fieldDrift(cat Catalog, rows []e2e.FieldRow, ran censusRuns, now time.Time) (noCensus bool, missing []string, out []HarnessDrift) {
	byHarness := map[string][]e2e.FieldRow{}
	for _, r := range rows {
		byHarness[r.Harness] = append(byHarness[r.Harness], r)
	}
	for _, c := range cat.Censuses {
		if newest, _ := cat.newestCensus(c.Harness); newest.id() == c.id() && now.Sub(c.At) <= missingWithin && byHarness[c.Harness] == nil {
			missing = append(missing, harnessName(c.Harness))
		}
	}
	for harness := range ran.newest {
		if byHarness[harness] == nil && !slices.Contains(missing, harnessName(harness)) {
			missing = append(missing, harnessName(harness))
		}
	}
	slices.Sort(missing)
	idx := indexCatalog(cat)
	for _, harness := range slices.Sorted(maps.Keys(byHarness)) {
		n := night{harness: harness, rows: byHarness[harness], ran: ran}
		for v := range rowBuilds(n.rows) {
			if versionLess(n.newest, v) {
				n.newest = v
			}
		}
		d := HarnessDrift{Harness: harness, Name: harnessName(harness), Version: n.newest, Partial: n.partial(n.newest)}
		prev, censused := cat.newestCensus(harness)
		d.First = !censused
		if censused {
			d.Previous = prev.Version
			if versionLess(d.Version, prev.Version) {
				d.Unreached = prev.Version
			}
		}
		if v := ran.newest[harness]; versionLess(d.Version, v) && versionLess(d.Unreached, v) {
			d.Unreached = v
		}
		d.additions(idx, n.seen())
		d.judgeChain(n, chooseBaseline(cat, n, judgedBuilds(cat, n), d.First))
		out = append(out, d)
	}
	return len(rows) == 0, missing, out
}

func harnessName(id string) string {
	for _, h := range e2e.Harnesses {
		if h.ID == id {
			return h.Name
		}
	}
	return id
}

func capabilityLabel(id string) string {
	for _, c := range e2e.Capabilities {
		if c.ID == id {
			return c.Label
		}
	}
	return id
}
