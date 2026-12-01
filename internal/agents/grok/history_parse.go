package grok

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

var errUnverifiedFork = errors.New("grok history: a forked session has a line without an event id, so what it copied cannot be told apart")

type grokMode int

const (
	grokCount grokMode = iota
	grokScan
	grokEmit
)

type grokLine struct {
	Timestamp   int64 `json:"timestamp"`
	TimestampUs int64 `json:"timestamp_us"`
	Params      struct {
		Update json.RawMessage `json:"update"`
		Meta   struct {
			EventID          string `json:"eventId"`
			AgentTimestampMs *int64 `json:"agentTimestampMs"`
			PromptID         string `json:"promptId"`
		} `json:"_meta"`
	} `json:"params"`
}

type grokXAITool struct {
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type grokUpdate struct {
	Kind    string          `json:"sessionUpdate"`
	Content json.RawMessage `json:"content"`
	Meta    struct {
		ModelID         string       `json:"modelId"`
		PromptIndex     *int64       `json:"promptIndex"`
		SyntheticPrompt bool         `json:"syntheticPrompt"`
		ToolNotRun      string       `json:"toolNotRun"`
		Tool            *grokXAITool `json:"x.ai/tool"`
	} `json:"_meta"`
	ToolCallID     string          `json:"toolCallId"`
	Status         json.RawMessage `json:"status"`
	Locations      []grokLocation  `json:"locations"`
	RawInput       json.RawMessage `json:"rawInput"`
	RawOutput      json.RawMessage `json:"rawOutput"`
	PromptID       string          `json:"prompt_id"`
	StopReason     string          `json:"stop_reason"`
	ElapsedMs      *int64          `json:"elapsed_ms"`
	Usage          *grokTurnUsage  `json:"usage"`
	ChildSessionID string          `json:"child_session_id"`
	SubagentType   string          `json:"subagent_type"`
	DurationMs     json.RawMessage `json:"duration_ms"`
	TaskID         string          `json:"task_id"`
	ToolCallRef    string          `json:"tool_call_id"`
	TokensBefore   *int64          `json:"tokens_before"`
	TokensAfter    *int64          `json:"tokens_after"`
}

type grokLocation struct {
	Path string `json:"path"`
}

func (u *grokUpdate) status() string {
	var s string
	if len(u.Status) == 0 || json.Unmarshal(u.Status, &s) != nil {
		return ""
	}
	return s
}

type grokChunk struct {
	index *int64
	text  string
}

type grokTurn struct {
	user      []grokChunk
	userLine  int64
	userAt    int64
	model     string
	reply     strings.Builder
	replied   bool
	tools     []*grokTool
	byID      map[string]*grokTool
	compacts  []grokCompaction
	ends      []grokEnd
	promptID  string
	firstLine int64
}

type grokCompaction struct {
	line, at, startAt int64
	before, after     *int64
}

type grokEnd struct {
	line, at   int64
	child      string
	status     string
	durationMs json.RawMessage
}

type grokReplay struct {
	h          *grokHistory
	dir        *os.Root
	id         string
	summary    grokSummary
	meta       grokMeta
	mode       grokMode
	paths      *grokPaths
	fork       bool
	forkedAtMs int64
	tainted    bool
	stopAt     func(*grokUpdate) bool
	stopped    bool
	start      map[string]any

	turnIdx    int
	turn       *grokTurn
	usage      *grokUsageIndex
	tasks      map[string]grokVerdict
	taskOf     map[string][]string
	children   map[string]grokChildVerdict
	open       map[string]*grokTool
	ended      map[string]bool
	checkpoint int64
	shellDir   string
	shellPrev  string
	firstAt    int64

	sink *grokSink
}

func newGrokReplay(id string, summary grokSummary, mode grokMode) *grokReplay {
	r := &grokReplay{id: id, summary: summary, mode: mode, fork: summary.forked(),
		tasks: map[string]grokVerdict{}, taskOf: map[string][]string{}, children: map[string]grokChildVerdict{}, open: map[string]*grokTool{}, ended: map[string]bool{}}
	if t, ok := parseGrokTime(summary.ForkedAt); ok {
		r.forkedAtMs = t.UnixMilli()
	}
	return r
}

func parseGrokTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil && t.UnixNano() > 0
}

func (r *grokReplay) run(ctx context.Context, updates io.Reader) error {
	err := eachGrokLine(ctx, updates, func(lineNo int64, raw []byte) (bool, error) {
		if err := r.line(lineNo, raw); err != nil {
			return false, err
		}
		return !r.stopped, nil
	})
	if err != nil {
		return err
	}
	return r.flush(nil, 0, 0, r.stopped)
}

func (r *grokReplay) line(lineNo int64, raw []byte) error {
	var l grokLine
	if raw[0] != '{' || json.Unmarshal(raw, &l) != nil {
		if r.fork {
			return errUnverifiedFork
		}
		r.tainted = r.tainted || r.mode != grokCount
		return nil
	}
	ev := l.Params.Meta.EventID
	if r.fork && ev == "" {
		return errUnverifiedFork
	}
	inherited := ev != "" && !strings.HasPrefix(ev, r.id+"-")
	if r.fork && !inherited && r.forkedAtMs > 0 && l.Params.Meta.AgentTimestampMs != nil && *l.Params.Meta.AgentTimestampMs < r.forkedAtMs {
		inherited = true
	}
	var u grokUpdate
	if len(l.Params.Update) == 0 {
		return nil
	}
	if json.Unmarshal(l.Params.Update, &u) != nil {
		r.tainted = r.tainted || r.mode != grokCount
		return nil
	}
	if u.Kind == "" {
		return nil
	}
	at := l.TimestampUs * 1000
	if at <= 0 {
		at = l.Timestamp * int64(time.Second)
	}
	if r.stopAt != nil && r.stopAt(&u) {
		r.stopped = true
		return nil
	}
	if !inherited && r.firstAt == 0 && at > 0 {
		r.firstAt = at
	}
	if r.turn == nil {
		r.turn = &grokTurn{byID: map[string]*grokTool{}, firstLine: lineNo}
	}
	t := r.turn
	if p := l.Params.Meta.PromptID; t.promptID == "" && !inherited && uuidShape.MatchString(p) {
		t.promptID = p
	}
	switch u.Kind {
	case "user_message_chunk":
		if !inherited {
			r.userChunk(t, &u, lineNo, at)
		}
	case "agent_message_chunk":
		if !inherited {
			t.reply.WriteString(chunkText(u.Content))
			t.replied = true
		}
	case "tool_call", "tool_call_update":
		r.toolUpdate(t, &u, lineNo, at, inherited)
	case "task_backgrounded":
		if u.ToolCallRef != "" && u.TaskID != "" {
			r.taskOf[u.ToolCallRef] = append(r.taskOf[u.ToolCallRef], u.TaskID)
		}
	case "compaction_checkpoint":
		r.checkpoint = at
	case "auto_compact_completed":
		if !inherited {
			t.compacts = append(t.compacts, grokCompaction{line: lineNo, at: at, startAt: r.checkpoint, before: u.TokensBefore, after: u.TokensAfter})
		}
		r.checkpoint = 0
	case "subagent_finished":
		if !inherited && u.ChildSessionID != "" {
			t.ends = append(t.ends, grokEnd{line: lineNo, at: at, child: u.ChildSessionID, status: u.status(), durationMs: u.DurationMs})
		}
	case "turn_completed":
		return r.flush(&u, lineNo, at, inherited)
	}
	return nil
}

func chunkText(raw json.RawMessage) string {
	var c struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &c) != nil || c.Type != "text" {
		return ""
	}
	return c.Text
}

func (r *grokReplay) userChunk(t *grokTurn, u *grokUpdate, lineNo, at int64) {
	t.model = firstNonEmpty(t.model, u.Meta.ModelID)
	if u.Meta.SyntheticPrompt {
		return
	}
	if len(t.user) == 0 {
		t.userLine, t.userAt = lineNo, at
	}
	t.user = append(t.user, grokChunk{index: u.Meta.PromptIndex, text: chunkText(u.Content)})
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (t *grokTurn) prompt() string {
	var b strings.Builder
	for i, c := range t.user {
		if i > 0 && (c.index == nil || t.user[i-1].index == nil || *c.index != *t.user[i-1].index) {
			b.WriteString("\n")
		}
		b.WriteString(c.text)
	}
	return b.String()
}

func (r *grokReplay) toolUpdate(t *grokTurn, u *grokUpdate, lineNo, at int64, inherited bool) {
	if u.ToolCallID == "" {
		return
	}
	tool := t.byID[u.ToolCallID]
	if prev := r.open[u.ToolCallID]; tool == nil && prev != nil {
		delete(r.open, u.ToolCallID)
		tool, prev.judged = prev, false
		t.byID[u.ToolCallID] = tool
		t.tools = append(t.tools, tool)
	}
	if tool == nil {
		tool = &grokTool{id: u.ToolCallID, callLine: lineNo, callAt: at, inherited: inherited}
		t.byID[u.ToolCallID] = tool
		t.tools = append(t.tools, tool)
	}
	tool.inherited = tool.inherited || inherited
	if x := u.Meta.Tool; x != nil {
		tool.name = firstNonEmpty(tool.name, x.Name)
		if len(x.Input) > 0 && string(x.Input) != "null" {
			tool.xaiInput = x.Input
		}
	}
	if len(u.RawInput) > 0 && string(u.RawInput) != "null" && (tool.input == nil || hasVariant(u.RawInput)) {
		tool.input = u.RawInput
	}
	for _, loc := range u.Locations {
		if loc.Path != "" && !slices.Contains(tool.locations, loc.Path) {
			tool.locations = append(tool.locations, loc.Path)
		}
	}
	if s := u.status(); s == "completed" || s == "failed" {
		tool.status, tool.endLine, tool.endAt = s, lineNo, at
		tool.output, tool.notRun = u.RawOutput, u.Meta.ToolNotRun
	}
}

func hasVariant(raw json.RawMessage) bool {
	var v struct {
		Variant *string `json:"variant"`
	}
	return json.Unmarshal(raw, &v) == nil && v.Variant != nil
}

func (r *grokReplay) flush(done *grokUpdate, lineNo, at int64, inherited bool) error {
	t := r.turn
	r.turn = nil
	if t == nil {
		return nil
	}
	for _, tool := range t.tools {
		r.judge(tool)
		if tool.status == "" {
			r.open[tool.id] = tool
		}
	}
	if r.mode != grokCount {
		for _, e := range t.ends {
			if r.childOf(e.child, nil).verdict() == grokTaint {
				r.tainted = true
			}
		}
	}
	if inherited || r.mode == grokScan {
		return nil
	}
	return r.emitTurn(t, done, lineNo, at)
}
