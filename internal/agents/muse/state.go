package muse

import (
	"maps"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type cursor struct {
	Path      string             `json:"path,omitempty"`
	Workspace string             `json:"workspace,omitempty"`
	Branch    string             `json:"branch,omitempty"`
	Version   string             `json:"version,omitempty"`
	Owner     string             `json:"owner,omitempty"`
	Started   bool               `json:"started,omitempty"`
	Primed    bool               `json:"primed,omitempty"`
	Boundary  int64              `json:"boundary,omitempty"`
	Resumed   int64              `json:"resumed,omitempty"`
	Ended     int64              `json:"ended,omitempty"`
	Streams   map[string]*stream `json:"streams,omitempty"`
	Children  map[string]*child  `json:"children,omitempty"`
	Subagents map[string]string  `json:"subagents,omitempty"`
}

type stream struct {
	Offset              int64                          `json:"offset"`
	Seq                 int64                          `json:"seq,omitempty"`
	Model               string                         `json:"model,omitempty"`
	Provider            string                         `json:"provider,omitempty"`
	ContextWindow       int64                          `json:"context_window,omitempty"`
	CompactionThreshold int64                          `json:"compaction_threshold,omitempty"`
	Bytes               contexttelemetry.CategoryBytes `json:"bytes"`
	Tasks               map[string]string              `json:"tasks,omitempty"`
	Calls               map[string]*call               `json:"calls,omitempty"`
}

type call struct {
	Name         string   `json:"name"`
	Run          string   `json:"run,omitempty"`
	Args         string   `json:"args,omitempty"`
	Skill        string   `json:"skill,omitempty"`
	SkillLoaded  bool     `json:"skill_loaded,omitempty"`
	PathAdmitted bool     `json:"path_admitted,omitempty"`
	Edits        []string `json:"edits,omitempty"`
	Admit        bool     `json:"admit,omitempty"`
	Started      int64    `json:"started,omitempty"`
	Ended        int64    `json:"ended,omitempty"`
	Outcome      string   `json:"outcome,omitempty"`
}

type child struct {
	Agent  string `json:"agent,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Linked bool   `json:"linked,omitempty"`
	Relink bool   `json:"relink,omitempty"`
	LinkAs string `json:"link_model,omitempty"`
	Bound  int64  `json:"bound,omitempty"`
	Called bool   `json:"called,omitempty"`
	Ended  bool   `json:"ended,omitempty"`
}

func newCursor() *cursor {
	return &cursor{Streams: map[string]*stream{}, Children: map[string]*child{}, Subagents: map[string]string{}}
}

func (c *cursor) normalize() {
	if c.Streams == nil {
		c.Streams = map[string]*stream{}
	}
	if c.Children == nil {
		c.Children = map[string]*child{}
	}
	if c.Subagents == nil {
		c.Subagents = map[string]string{}
	}
}

func (c *cursor) stream(name string) *stream {
	s := c.Streams[name]
	if s == nil {
		s = &stream{}
		c.Streams[name] = s
	}
	if s.Tasks == nil {
		s.Tasks = map[string]string{}
	}
	if s.Calls == nil {
		s.Calls = map[string]*call{}
	}
	return s
}

func (c *cursor) linkedChildren() []string {
	var out []string
	for id, ch := range c.Children {
		if ch.Linked {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (c *cursor) offsets() map[string]int64 {
	out := map[string]int64{}
	for name, s := range c.Streams {
		if s.Offset > 0 {
			out[name] = s.Offset
		}
	}
	return out
}

type contentRule struct {
	prompts, tools bool
	admit          func(cwd, target string, isDir bool) bool
}

type sink interface {
	emit(ev spool.Event) bool
	touch(sessionID string, at time.Time, tool string, paths []string, extra map[string]any, telemetryOnly bool) bool
}

type collector struct {
	events []spool.Event
}

func (c *collector) emit(ev spool.Event) bool {
	ev.Attrs = maps.Clone(ev.Attrs)
	c.events = append(c.events, ev)
	return true
}

func (c *collector) touch(sessionID string, at time.Time, tool string, paths []string, extra map[string]any, _ bool) bool {
	attrs := maps.Clone(extra)
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrs[semconv.GenAIMainAgentNameKey] = museTool
	attrs[semconv.GenAIToolNameKey] = tool
	attrs[semconv.TermaFilesPathsKey] = slices.Clone(paths)
	c.events = append(c.events, spool.Event{Name: semconv.TermaFilesTouchedEvent, SessionID: sessionID, Time: at, Attrs: attrs})
	return true
}
