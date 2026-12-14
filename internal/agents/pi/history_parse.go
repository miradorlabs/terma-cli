package pi

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
)

const (
	maxSegRecords  = 256
	maxIssuerWalk  = 256
	nestedStatusOK = "ok"
)

type piPart struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type piNested struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Status     string          `json:"status"`
	Arguments  json.RawMessage `json:"arguments"`
	DurationMs *float64        `json:"durationMs"`
	Error      string          `json:"error"`
}

type piMessage struct {
	Role                string          `json:"role"`
	Content             json.RawMessage `json:"content"`
	Timestamp           json.RawMessage `json:"timestamp"`
	DurationMs          *float64        `json:"durationMs"`
	Provider            string          `json:"provider"`
	Model               string          `json:"model"`
	ResponseModel       string          `json:"responseModel"`
	ResponseID          string          `json:"responseId"`
	StopReason          string          `json:"stopReason"`
	ThinkingLevel       string          `json:"thinkingLevel"`
	ErrorMessage        string          `json:"errorMessage"`
	Usage               *piUsage        `json:"usage"`
	ContextWindow       *float64        `json:"contextWindow"`
	TokensLimit         *float64        `json:"tokensLimit"`
	CompactionThreshold *float64        `json:"compactionThreshold"`
	ToolCallID          string          `json:"toolCallId"`
	ToolName            string          `json:"toolName"`
	IsError             bool            `json:"isError"`
	StructuredContent   json.RawMessage `json:"structuredContent"`
	Details             *struct {
		Server json.RawMessage `json:"server"`
		Tool   json.RawMessage `json:"tool"`
	} `json:"details"`
	NestedCalls *struct {
		Calls []piNested `json:"calls"`
	} `json:"nestedCalls"`
}

type piEntry struct {
	Type                string          `json:"type"`
	ID                  string          `json:"id"`
	ParentID            string          `json:"parentId"`
	Timestamp           json.RawMessage `json:"timestamp"`
	Message             *piMessage      `json:"message"`
	Content             json.RawMessage `json:"content"`
	CustomType          string          `json:"customType"`
	Details             json.RawMessage `json:"details"`
	Name                string          `json:"name"`
	Summary             string          `json:"summary"`
	Reason              string          `json:"reason"`
	TokensBefore        *float64        `json:"tokensBefore"`
	TokensAfter         *float64        `json:"tokensAfter"`
	ContextWindow       *float64        `json:"contextWindow"`
	TokensLimit         *float64        `json:"tokensLimit"`
	CompactionThreshold *float64        `json:"compactionThreshold"`
	FromHook            bool            `json:"fromHook"`
	Usage               *piUsage        `json:"usage"`
	Provider            string          `json:"provider"`
	ModelID             string          `json:"modelId"`
	Model               string          `json:"model"`
	Kind                string          `json:"kind"`
}

type piNode struct {
	parent              string
	turnUser            string
	custom              string
	provider            string
	model               string
	toolCalls           []string
	bytes               contexttelemetry.CategoryBytes
	contextWindow       int64
	compactionThreshold int64
}

type pendingKey struct{ entry, call string }

type pendingTool struct {
	name, rawPath, args string
}

type parser struct {
	sessionID   string
	cwd         string
	home        string
	fallbackMs  float64
	headerMs    float64
	fork        *forkProvenance
	supplements bool
	metaOnly    bool
	emit        func(agents.HistorySegment) error

	nodes   map[string]*piNode
	pending map[pendingKey]pendingTool

	spans   []*tracepb.Span
	records []*logspb.LogRecord
	supp    []*logspb.LogRecord
}

func decodeEntry(line []byte, onLoss func()) (piEntry, bool) {
	var e piEntry
	if err := json.Unmarshal(line, &e); err != nil {
		if onLoss != nil {
			onLoss()
		}
		if _, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok {
			return piEntry{}, false
		}
	}
	if onLoss != nil && e.Type == "message" {
		if e.ID == "" || e.Message == nil || e.Message.Role == "" {
			onLoss()
		} else if e.Message.Role == "user" || e.Message.Role == "assistant" {
			raw := e.Message.Content
			var blocks []struct {
				piPart
				Text *string `json:"text"`
			}
			if len(raw) == 0 || raw[0] != '"' && (raw[0] != '[' || json.Unmarshal(raw, &blocks) != nil) {
				onLoss()
			} else {
				for _, block := range blocks {
					if block.Type == "text" && block.Text == nil {
						onLoss()
						break
					}
				}
			}
		}
	}
	return e, e.ID != ""
}

func (p *parser) entryMs(e *piEntry, preferMessage bool) (float64, bool) {
	var entry, msg float64
	var entryOK, msgOK bool
	entry, entryOK = parseMs(e.Timestamp)
	if e.Message != nil {
		msg, msgOK = parseMs(e.Message.Timestamp)
	}
	switch {
	case preferMessage && msgOK:
		return msg, true
	case entryOK:
		return entry, true
	case msgOK:
		return msg, true
	}
	return p.fallbackMs, false
}

func (p *parser) copied(e *piEntry) bool {
	if p.fork == nil {
		return false
	}
	if p.fork.ids[e.ID] {
		return true
	}
	entry, ok := parseMs(e.Timestamp)
	if !ok || entry < p.headerMs {
		return true
	}
	if e.Message != nil {
		if msg, ok := parseMs(e.Message.Timestamp); ok && msg < p.headerMs {
			return true
		}
	}
	return false
}

func (p *parser) index(e *piEntry) *piNode {
	n := &piNode{parent: e.ParentID}
	if parent := p.nodes[e.ParentID]; parent != nil && e.ParentID != e.ID {
		n.turnUser, n.custom = parent.turnUser, parent.custom
		n.provider, n.model = parent.provider, parent.model
		n.bytes = parent.bytes
		n.contextWindow, n.compactionThreshold = parent.contextWindow, parent.compactionThreshold
	}
	switch {
	case e.Type == "message" && e.Message != nil && e.Message.Role == "user":
		n.turnUser = e.ID
	case e.Type == "custom_message":
		n.custom = e.ID
	case e.Type == "message" && e.Message != nil && e.Message.Role == "assistant":
		n.provider, n.model = e.Message.Provider, e.Message.Model
		for _, part := range parts(e.Message.Content) {
			if part.Type == "toolCall" && part.ID != "" {
				n.toolCalls = append(n.toolCalls, part.ID)
			}
		}
	case e.Type == "model_change":
		n.provider, n.model = e.Provider, e.ModelID
	}
	p.updateNodeContext(n, e)
	p.nodes[e.ID] = n
	return n
}

func (n *piNode) turn() string { return cmp.Or(n.turnUser, n.custom) }

func parts(raw json.RawMessage) []piPart {
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var out []piPart
	if err := json.Unmarshal(raw, &out); err != nil {
		if _, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok {
			return nil
		}
	}
	return out
}

func (p *parser) handle(e piEntry) error {
	n := p.index(&e)
	if p.copied(&e) {
		return nil
	}
	switch e.Type {
	case "message":
		if e.Message == nil {
			return nil
		}
		switch e.Message.Role {
		case "user":
			p.prompt(&e)
		case "assistant":
			p.chat(&e, n)
		case "toolResult":
			p.toolResult(&e)
		}
	case "custom_message":
		p.customMessage(&e, n)
	case "session_info":
		p.title(&e)
	case "compaction":
		p.compaction(&e, n)
	case "usage":
		p.spend(&e)
	}
	return p.maybeFlush()
}

func (p *parser) issuerOf(from, toolCallID string) string {
	cur := from
	for range maxIssuerWalk {
		n := p.nodes[cur]
		if n == nil {
			return ""
		}
		if slices.Contains(n.toolCalls, toolCallID) {
			return cur
		}
		if n.parent == cur {
			return ""
		}
		cur = n.parent
	}
	return ""
}

func (p *parser) registerTools(e *piEntry) {
	for _, part := range parts(e.Message.Content) {
		if part.Type != "toolCall" || part.ID == "" {
			continue
		}
		var args struct {
			Path json.RawMessage `json:"path"`
		}
		var rawPath string
		if json.Unmarshal(part.Arguments, &args) == nil && len(args.Path) > 0 {
			_ = json.Unmarshal(args.Path, &rawPath)
		}
		p.pending[pendingKey{e.ID, part.ID}] = pendingTool{name: part.Name, rawPath: rawPath, args: compactArgs(part.Arguments)}
	}
}

func (p *parser) maybeFlush() error {
	if len(p.spans)+len(p.records)+len(p.supp) < maxSegRecords {
		return nil
	}
	return p.flush()
}

func (p *parser) flush() error {
	if len(p.spans)+len(p.records)+len(p.supp) == 0 {
		return nil
	}
	seg := agents.HistorySegment{
		SourceSystem: name,
		SessionID:    p.sessionID,
		Cwd:          p.cwd,
		RecordCount:  len(p.spans) + len(p.records) + len(p.supp),
	}
	if p.metaOnly {
		p.spans, p.records, p.supp = nil, nil, nil
		return p.emit(seg)
	}
	if len(p.spans) > 0 {
		seg.NativeTraces = tracesOf(p.spans)
	}
	if len(p.records) > 0 {
		seg.NativeLogs = logsOf(name, scope, scopeVersion, p.records)
	}
	if len(p.supp) > 0 {
		seg.SupplementalLogs = logsOf(termaScope, termaScope, "", p.supp)
	}
	p.spans, p.records, p.supp = nil, nil, nil
	return p.emit(seg)
}
