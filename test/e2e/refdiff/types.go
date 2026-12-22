package refdiff

import (
	"encoding/json"
	"time"
)

const SchemaVersion = 1

type Snapshot struct {
	SchemaVersion int       `json:"schema_version"`
	Harness       string    `json:"harness"`
	Version       string    `json:"version"`
	Platform      string    `json:"platform"`
	CapturedAt    time.Time `json:"captured_at"`
	Capture       Capture   `json:"capture"`

	Model        map[string]any `json:"model,omitempty"`
	Prompt       map[string]any `json:"prompt,omitempty"`
	Tools        []any          `json:"tools,omitempty"`
	Caching      map[string]any `json:"caching,omitempty"`
	Request      map[string]any `json:"request,omitempty"`
	SideRequests []any          `json:"side_requests"`
	Behavior     map[string]any `json:"behavior,omitempty"`
	Telemetry    map[string]any `json:"telemetry,omitempty"`
	Hooks        map[string]any `json:"hooks,omitempty"`
	CLI          map[string]any `json:"cli,omitempty"`
	Config       map[string]any `json:"config,omitempty"`
	Network      map[string]any `json:"network,omitempty"`
	Storage      map[string]any `json:"storage,omitempty"`
	Filesystem   map[string]any `json:"filesystem,omitempty"`
	Binary       map[string]any `json:"binary,omitempty"`
	Support      *Support       `json:"support,omitempty"`

	Live map[string]any `json:"live,omitempty"`

	Docs map[string]any `json:"docs,omitempty"`
}

type Support struct {
	Capabilities []Capability `json:"capabilities,omitempty"`
	Status       string       `json:"status"`
}

type Capability struct {
	ID       string `json:"id"`
	Label    string `json:"label,omitempty"`
	Platform string `json:"platform"`
	Result   string `json:"result"`
	Why      string `json:"why,omitempty"`
}

type Capture struct {
	Command     []string             `json:"command,omitempty"`
	Partial     bool                 `json:"partial"`
	Truncated   bool                 `json:"truncated,omitempty"`
	Notes       []string             `json:"notes,omitempty"`
	Sections    map[string]time.Time `json:"sections,omitempty"`
	AttemptedAt *time.Time           `json:"attempted_at,omitempty"`
	Attempts    int                  `json:"attempts,omitempty"`
	AnnouncedAt *time.Time           `json:"announced_at,omitempty"`
	PendingPost bool                 `json:"announcement_pending,omitempty"`
}

var Sections = []string{"model", "prompt", "tools", "caching", "request", "side_requests", "behavior",
	"telemetry", "hooks", "cli", "config", "network", "storage", "filesystem", "binary", "support"}

func (s *Snapshot) Tree() map[string]any {
	data, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	return m
}

type Diff struct {
	SchemaVersion int            `json:"schema_version"`
	Harness       string         `json:"harness"`
	From          string         `json:"from"`
	To            string         `json:"to"`
	GeneratedAt   time.Time      `json:"generated_at"`
	Source        *DiffSource    `json:"source"`
	Changelog     *ChangelogNote `json:"changelog"`
	Build         *Build         `json:"build,omitempty"`
	Summary       DiffSummary    `json:"summary"`
	Changes       []Change       `json:"changes"`
}

type DiffSource struct {
	Compare string `json:"compare"`
}

type ChangelogNote struct {
	URL       string `json:"url"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

const (
	MaxChangelogText = 128 << 10
	MaxChangelogLine = 2000
)

type DiffSummary struct {
	Changes      int            `json:"changes"`
	Categories   map[string]int `json:"categories"`
	Impact       map[string]int `json:"impact"`
	Undocumented *int           `json:"undocumented"`
}

type Change struct {
	ID         string       `json:"id"`
	Category   string       `json:"category"`
	Op         string       `json:"op"`
	Path       []string     `json:"path"`
	Title      string       `json:"title"`
	Impact     string       `json:"impact"`
	Before     any          `json:"before"`
	After      any          `json:"after"`
	TextDiff   *string      `json:"text_diff"`
	Stats      *TextStats   `json:"stats,omitempty"`
	Terma      *TermaEffect `json:"terma"`
	Source     *SourceNote  `json:"source"`
	Documented *bool        `json:"documented"`
}

type TextStats struct {
	AddedChars   int `json:"added_chars"`
	RemovedChars int `json:"removed_chars"`
}

type TermaEffect struct {
	Capabilities []string `json:"capabilities"`
}

type SourceNote struct {
	Refs []SourceRef `json:"refs"`
	Gone bool        `json:"gone"`
}

type SourceRef struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	URL  string `json:"url"`
}
