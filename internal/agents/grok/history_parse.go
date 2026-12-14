package grok

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

var errUnverifiedFork = errors.New("grok history: a forked session has a line without an event id, so what it copied cannot be told apart")

type grokMode int

const (
	grokCount grokMode = iota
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
		ModelID             string       `json:"modelId"`
		PromptIndex         *int64       `json:"promptIndex"`
		SyntheticPrompt     bool         `json:"syntheticPrompt"`
		ToolNotRun          string       `json:"toolNotRun"`
		Tool                *grokXAITool `json:"x.ai/tool"`
		ContextWindow       int64        `json:"contextWindow"`
		CompactionThreshold int64        `json:"compactionThreshold"`
	} `json:"_meta"`
	ToolCallID          string          `json:"toolCallId"`
	Status              json.RawMessage `json:"status"`
	Locations           []grokLocation  `json:"locations"`
	RawInput            json.RawMessage `json:"rawInput"`
	RawOutput           json.RawMessage `json:"rawOutput"`
	PromptID            string          `json:"prompt_id"`
	StopReason          string          `json:"stop_reason"`
	ElapsedMs           *int64          `json:"elapsed_ms"`
	Usage               *grokTurnUsage  `json:"usage"`
	ChildSessionID      string          `json:"child_session_id"`
	DurationMs          json.RawMessage `json:"duration_ms"`
	TokensBefore        *int64          `json:"tokens_before"`
	TokensAfter         *int64          `json:"tokens_after"`
	ContextWindow       int64           `json:"context_window"`
	CompactionThreshold int64           `json:"compaction_threshold"`
	Trigger             string          `json:"trigger"`
	Reason              string          `json:"reason"`
	Auto                *bool           `json:"auto"`
	Summary             string          `json:"summary"`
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

type grokPromptSkill struct {
	line, at int64
	name     string
}

type grokTurn struct {
	user         []grokChunk
	userLine     int64
	userAt       int64
	model        string
	reply        strings.Builder
	replied      bool
	tools        []*grokTool
	byID         map[string]*grokTool
	compacts     []grokCompaction
	promptSkills []grokPromptSkill
	ends         []grokEnd
	promptID     string
	firstLine    int64
}

type grokCompaction struct {
	line, at, startAt                  int64
	before, after                      *int64
	trigger                            string
	contextWindow, compactionThreshold int64
}

type grokEnd struct {
	line, at   int64
	child      string
	status     string
	durationMs json.RawMessage
}

type grokReplay struct {
	onLoss     func()
	dir        *os.Root
	home       string
	id         string
	parentID   string
	summary    grokSummary
	meta       grokMeta
	mode       grokMode
	fork       bool
	forkedAtMs int64
	start      map[string]any

	contextWindow       int64
	compactionThreshold int64
	bytes               contexttelemetry.ByteTracker

	turnIdx    int
	turn       *grokTurn
	usage      *grokUsageIndex
	launched   map[string]bool
	open       map[string]*grokTool
	ended      map[string]bool
	checkpoint int64
	firstAt    int64

	sink *grokSink
}

func newGrokReplay(id string, summary grokSummary, mode grokMode) *grokReplay {
	r := &grokReplay{
		id: id, summary: summary, mode: mode, fork: summary.forked(),
		contextWindow: summary.ContextWindow, compactionThreshold: summary.CompactionThreshold,
		launched: map[string]bool{}, open: map[string]*grokTool{}, ended: map[string]bool{},
	}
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
		return true, r.line(lineNo, raw)
	})
	if err != nil {
		return err
	}
	return r.flush(nil, 0, 0, false)
}

func (r *grokReplay) line(lineNo int64, raw []byte) error {
	var l grokLine
	if raw[0] != '{' || json.Unmarshal(raw, &l) != nil {
		if r.onLoss != nil {
			r.onLoss()
		}
		if r.fork {
			return errUnverifiedFork
		}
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
		if r.onLoss != nil {
			r.onLoss()
		}
		return nil
	}
	if u.Kind == "" {
		return nil
	}
	r.updateContextWindow(cmp.Or(u.ContextWindow, u.Meta.ContextWindow), cmp.Or(u.CompactionThreshold, u.Meta.CompactionThreshold))
	at := l.TimestampUs * 1000
	if at <= 0 {
		at = l.Timestamp * int64(time.Second)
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
		txt := r.chunkText(u.Content)
		r.bytes.AddMessages("", int64(len(txt)))
		if !inherited {
			r.userChunk(t, &u, lineNo, at)
		}
	case "agent_message_chunk":
		txt := r.chunkText(u.Content)
		r.bytes.AddMessages("", int64(len(txt)))
		if !inherited {
			t.reply.WriteString(txt)
			t.replied = true
		}
	case "tool_call", "tool_call_update":
		r.toolUpdate(t, &u, lineNo, at, inherited)
	case "compaction_checkpoint":
		r.checkpoint = at
	case "auto_compact_completed", "manual_compact_completed", "compact_completed":
		r.bytes.Compact("", int64(len(u.Summary)))
		if !inherited {
			trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(u.Trigger, u.Reason), u.Auto)
			if trigger == "" {
				switch u.Kind {
				case "auto_compact_completed":
					trigger = semconv.TermaCompactionTriggerAuto
				case "manual_compact_completed":
					trigger = semconv.TermaCompactionTriggerManual
				}
			}
			t.compacts = append(t.compacts, grokCompaction{
				line: lineNo, at: at, startAt: r.checkpoint, before: u.TokensBefore, after: u.TokensAfter,
				trigger: trigger, contextWindow: r.contextWindow, compactionThreshold: r.compactionThreshold,
			})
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

func (r *grokReplay) chunkText(raw json.RawMessage) string {
	var c struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &c) != nil || c.Type == "" {
		if r.onLoss != nil {
			r.onLoss()
		}
		return ""
	}
	if c.Type != "text" {
		return ""
	}
	return c.Text
}

func (r *grokReplay) userChunk(t *grokTurn, u *grokUpdate, lineNo, at int64) {
	t.model = cmp.Or(t.model, u.Meta.ModelID)
	txt := r.chunkText(u.Content)
	if u.Meta.SyntheticPrompt {
		for _, sk := range contexttelemetry.ExtractPromptSkills(txt) {
			t.promptSkills = append(t.promptSkills, grokPromptSkill{line: lineNo, at: at, name: sk})
		}
		return
	}
	if len(t.user) == 0 {
		t.userLine, t.userAt = lineNo, at
	}
	t.user = append(t.user, grokChunk{index: u.Meta.PromptIndex, text: txt})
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
		tool = prev
		t.byID[u.ToolCallID] = tool
		t.tools = append(t.tools, tool)
	}
	if tool == nil {
		tool = &grokTool{id: u.ToolCallID, callAt: at, inherited: inherited}
		t.byID[u.ToolCallID] = tool
		t.tools = append(t.tools, tool)
	}
	tool.inherited = tool.inherited || inherited
	if x := u.Meta.Tool; x != nil {
		tool.name = cmp.Or(tool.name, x.Name)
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
		if tool.status == "" {
			inLen := len(tool.input)
			if len(tool.xaiInput) > 0 {
				inLen = len(tool.xaiInput)
			}
			r.bytes.AddTools("", int64(len(tool.name)+inLen))
			r.bytes.AddToolResult("", tool.name, int64(len(u.RawOutput)))
		}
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
		r.prep(tool)
		if tool.status == "" {
			r.open[tool.id] = tool
		}
	}
	if inherited {
		return nil
	}
	return r.emitTurn(t, done, lineNo, at)
}
