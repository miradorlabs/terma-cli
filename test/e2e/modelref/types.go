package main

import (
	"time"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

const schemaVersion = 1

type Index struct {
	SchemaVersion int          `json:"schema_version"`
	GeneratedAt   time.Time    `json:"generated_at"`
	Vendors       []VendorInfo `json:"vendors"`
	Models        []Entry      `json:"models"`
}

type VendorInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Docs      string `json:"docs"`
	Changelog string `json:"changelog"`
	Models    int    `json:"models"`
}

type Entry struct {
	ID              string      `json:"id"`
	Vendor          string      `json:"vendor"`
	Name            string      `json:"name"`
	Family          string      `json:"family"`
	Status          *string     `json:"status"`
	ReleasedAt      *string     `json:"released_at"`
	FirstSeen       time.Time   `json:"first_seen"`
	Predecessor     *string     `json:"predecessor"`
	Successor       *string     `json:"successor"`
	ContextWindow   *int64      `json:"context_window"`
	MaxOutput       *int64      `json:"max_output"`
	KnowledgeCutoff *string     `json:"knowledge_cutoff"`
	Reasoning       *bool       `json:"reasoning"`
	Harnesses       []string    `json:"harnesses"`
	LastChange      *LastChange `json:"last_change"`
	Probed          bool        `json:"probed"`
}

type LastChange struct {
	At      time.Time `json:"at"`
	Changes int       `json:"changes"`
}

type Snapshot struct {
	SchemaVersion int       `json:"schema_version"`
	ID            string    `json:"id"`
	Vendor        string    `json:"vendor"`
	Name          string    `json:"name"`
	Family        string    `json:"family"`
	FirstSeen     time.Time `json:"first_seen"`
	Listed        bool      `json:"listed"`

	Facts         map[string]any            `json:"facts"`
	Provenance    map[string]map[string]any `json:"provenance"`
	Disagreements []string                  `json:"disagreements"`
	Sources       map[string]string         `json:"sources"`

	Docs      map[string]Page `json:"docs"`
	API       *API            `json:"api"`
	Harnesses []HarnessUse    `json:"harnesses"`
}

type Page struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Text  string `json:"text"`
}

type API struct {
	Listing map[string]any `json:"listing,omitempty"`
	Probes  *Probes        `json:"probes,omitempty"`
}

type Probes struct {
	At            time.Time              `json:"at"`
	Endpoint      string                 `json:"endpoint"`
	Unavailable   string                 `json:"unavailable,omitempty"`
	Params        map[string]ProbeResult `json:"params"`
	Tokens        map[string]int         `json:"tokens,omitempty"`
	TokenizerLike []string               `json:"tokenizer_like,omitempty"`
	Response      *ResponseShape         `json:"response,omitempty"`

	Errors       []string `json:"-"`
	unanswered   map[string]bool
	streamMissed bool
	keyRefused   bool
	complete     bool
}

type ProbeResult struct {
	Accepted bool   `json:"accepted"`
	Status   int    `json:"status"`
	Error    string `json:"error,omitempty"`
}

type ResponseShape struct {
	Model        string   `json:"model,omitempty"`
	UsageKeys    []string `json:"usage_keys,omitempty"`
	Headers      []string `json:"headers,omitempty"`
	StreamEvents []string `json:"stream_events,omitempty"`
}

type HarnessUse struct {
	Harness string         `json:"harness"`
	Name    string         `json:"name"`
	Role    string         `json:"role"`
	Label   string         `json:"label,omitempty"`
	First   string         `json:"first"`
	Last    string         `json:"last"`
	Builds  int            `json:"builds"`
	Current bool           `json:"current"`
	Params  map[string]any `json:"params,omitempty"`
}

type Timeline struct {
	SchemaVersion int               `json:"schema_version"`
	ID            string            `json:"id"`
	Steps         []Step            `json:"steps"`
	Archives      []TimelineArchive `json:"archives,omitempty"`
}

type TimelineArchive struct {
	File  string    `json:"file"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
	Steps int       `json:"steps"`
}

type Step struct {
	At      time.Time        `json:"at"`
	Event   string           `json:"event"`
	Changes []refdiff.Change `json:"changes"`
}

type Notes struct {
	SchemaVersion    int              `json:"schema_version"`
	ID               string           `json:"id"`
	Predecessor      *string          `json:"predecessor"`
	WhatsNew         *Page            `json:"whats_new"`
	VendorHighlights []string         `json:"vendor_highlights"`
	Changelog        []ChangelogEntry `json:"changelog"`
	Changes          []refdiff.Change `json:"changes"`
	Highlights       []string         `json:"highlights"`
}

type ChangelogEntry struct {
	Date string `json:"date"`
	URL  string `json:"url"`
	Text string `json:"text"`
}

type Recent struct {
	SchemaVersion int           `json:"schema_version"`
	GeneratedAt   time.Time     `json:"generated_at"`
	Events        []RecentEvent `json:"events"`
}

type RecentEvent struct {
	At         time.Time `json:"at"`
	Model      string    `json:"model"`
	Vendor     string    `json:"vendor"`
	Name       string    `json:"name"`
	Event      string    `json:"event"`
	Changes    int       `json:"changes"`
	Highlights []string  `json:"highlights"`
}
