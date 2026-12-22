package main

import (
	"time"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

const schemaVersion = refdiff.SchemaVersion

type (
	Snapshot      = refdiff.Snapshot
	Capture       = refdiff.Capture
	Diff          = refdiff.Diff
	DiffSource    = refdiff.DiffSource
	ChangelogNote = refdiff.ChangelogNote
	DiffSummary   = refdiff.DiffSummary
	Change        = refdiff.Change
	TextStats     = refdiff.TextStats
	TermaEffect   = refdiff.TermaEffect
	SourceNote    = refdiff.SourceNote
	SourceRef     = refdiff.SourceRef
)

var sections = refdiff.Sections

type Index struct {
	SchemaVersion int            `json:"schema_version"`
	GeneratedAt   time.Time      `json:"generated_at"`
	Harnesses     []HarnessEntry `json:"harnesses"`
}

type HarnessEntry struct {
	ID              string      `json:"id"`
	Name            string      `json:"name"`
	Vendor          string      `json:"vendor"`
	Homepage        string      `json:"homepage,omitempty"`
	Source          *SourceInfo `json:"source"`
	Changelog       string      `json:"changelog,omitempty"`
	Latest          string      `json:"latest"`
	Support         string      `json:"support"`
	VersionsTracked int         `json:"versions_tracked"`
	FirstTracked    string      `json:"first_tracked,omitempty"`
	LastChange      *LastChange `json:"last_change"`
}

type SourceInfo struct {
	Repo     string `json:"repo"`
	URL      string `json:"url"`
	Language string `json:"language"`
}

type LastChange struct {
	From       string         `json:"from"`
	To         string         `json:"to"`
	At         time.Time      `json:"at"`
	ReleasedAt *time.Time     `json:"released_at"`
	Changes    int            `json:"changes"`
	Categories map[string]int `json:"categories"`
}

type HarnessIndex struct {
	SchemaVersion int            `json:"schema_version"`
	Harness       HarnessEntry   `json:"harness"`
	Versions      []VersionEntry `json:"versions"`
}

type VersionEntry struct {
	Version      string         `json:"version"`
	ReleasedAt   *time.Time     `json:"released_at"`
	CapturedAt   time.Time      `json:"captured_at"`
	Platforms    []string       `json:"platforms"`
	Support      string         `json:"support"`
	Previous     *string        `json:"previous"`
	Changes      int            `json:"changes"`
	Categories   map[string]int `json:"categories"`
	Impact       map[string]int `json:"impact"`
	Undocumented *int           `json:"undocumented"`
	Highlights   []string       `json:"highlights"`
	Signing      *string        `json:"signing"`
	Build        *refdiff.Build `json:"build,omitempty"`
	Note         string         `json:"note,omitempty"`
	Partial      bool           `json:"partial,omitempty"`
	NeedsChecks  bool           `json:"needs_checks,omitempty"`
	AttemptedAt  *time.Time     `json:"attempted_at,omitempty"`
	Attempts     int            `json:"attempts,omitempty"`
}

type Changelogs struct {
	SchemaVersion int                      `json:"schema_version"`
	Harness       string                   `json:"harness"`
	Versions      map[string]ChangelogNote `json:"versions"`
}

type Timeline struct {
	SchemaVersion int               `json:"schema_version"`
	Harness       string            `json:"harness"`
	Steps         []TimelineStep    `json:"steps"`
	Archives      []TimelineArchive `json:"archives,omitempty"`
}

type TimelineArchive struct {
	File  string `json:"file"`
	First string `json:"first"`
	Last  string `json:"last"`
	Steps int    `json:"steps"`
}

type TimelineStep struct {
	Version  string           `json:"version"`
	Previous string           `json:"previous"`
	Changes  []TimelineChange `json:"changes"`
}

type TimelineChange struct {
	ID         string `json:"id"`
	Category   string `json:"category"`
	Op         string `json:"op"`
	Title      string `json:"title"`
	Impact     string `json:"impact"`
	Documented *bool  `json:"documented"`
}

type Recent struct {
	SchemaVersion int           `json:"schema_version"`
	GeneratedAt   time.Time     `json:"generated_at"`
	Versions      []RecentEntry `json:"versions"`
}

type RecentEntry struct {
	Harness string `json:"harness"`
	Name    string `json:"name"`
	VersionEntry
}
