package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/session"
)

type claudeAPIRequestMeta struct {
	QuerySource         string
	Effort              string
	Model               string
	SystemBytes         int64
	ToolsBytes          int64
	CompactionThreshold int64
}

type claudePendingTool struct {
	Name      string
	InputJSON string
	Cwd       string
	At        time.Time
	PromptID  string
	AgentID   string
}

type claudePendingCall struct {
	key                 string
	cwd                 string
	branch              string
	sessionID           string
	agentID             string
	promptID            string
	requestID           string
	requestRef          string
	messageID           string
	model               string
	effort              string
	querySource         string
	isSidechain         bool
	compactionThreshold int64
	speed               string
	stopReason          string
	isAPIError          bool
	costUSD             *float64
	durationMs          *int64
	at                  time.Time
	hasUsage            bool
	inputTokens         int64
	outputTokens        int64
	cacheRead           int64
	cacheCreation       int64
	cache5m             int64
	cache1h             int64
	textUUID            string
	textAt              time.Time
	textParts           []string
	preSnap             contexttelemetry.CategoryBytes
	msgBytes            int64
	toolBytes           int64
}

type claudeHistoryParser struct {
	sessionID         string
	emit              func(agents.HistorySegment) error
	serviceName       string
	serviceVersion    string
	seq               int64
	promptID          string
	bytes             contexttelemetry.ByteTracker
	subagentMeta      map[string]contexttelemetry.AgentIdentity
	lastModel         map[string]string
	lastContextWindow map[string]int64

	apiReqs  map[string]claudeAPIRequestMeta
	tools    map[string]claudePendingTool
	pending  *claudePendingCall
	held     []claudeHeldPrompt
	heldSupp []claudeHeldSupp
	native   bool

	unmarkedCopies bool

	segStarted  bool
	segCwd      string
	segBranch   string
	segRecords  []*logspb.LogRecord
	suppRecords []*logspb.LogRecord
}

func newClaudeHistoryParser(sessionID string, emit func(agents.HistorySegment) error) *claudeHistoryParser {
	return &claudeHistoryParser{
		sessionID:         sessionID,
		emit:              emit,
		serviceName:       claudeServiceCLI,
		apiReqs:           map[string]claudeAPIRequestMeta{},
		tools:             map[string]claudePendingTool{},
		lastModel:         map[string]string{},
		lastContextWindow: map[string]int64{},
	}
}

func (p *claudeHistoryParser) readFile(ctx context.Context, path, defaultAgentID string) error {
	if err := p.flushPendingCall(); err != nil {
		return err
	}
	if err := p.releaseHeldPrompts(); err != nil {
		return err
	}
	if defaultAgentID != "" {
		if err := p.flushSegment(); err != nil {
			return err
		}
	}
	p.promptID = ""
	return readJSONLLines(ctx, path, func(line []byte) error {
		return p.handleLine(line, defaultAgentID)
	})
}

func (p *claudeHistoryParser) finish() error {
	if err := p.flushPendingCall(); err != nil {
		return err
	}
	if err := p.releaseHeldPrompts(); err != nil {
		return err
	}
	return p.flushSegment()
}

func (p *claudeHistoryParser) handleLine(line []byte, defaultAgentID string) error {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return nil
	}
	var rec claudeTranscriptLine
	if json.Unmarshal(line, &rec) != nil {
		return nil
	}
	if rec.SessionID != "" && session.ValidID(rec.SessionID) && p.sessionID == "" {
		p.sessionID = rec.SessionID
	}
	if p.copiedFromOtherSession(&rec) {
		p.skipCopiedLine(&rec)
		return nil
	}
	if rec.Version != "" && p.serviceVersion == "" {
		p.serviceVersion = rec.Version
	}
	if rec.Entrypoint == "claude-desktop" || rec.Entrypoint == "desktop" {
		p.serviceName = claudeServiceDesktop
	}

	switch rec.Type {
	case "api-request":
		p.recordAPIRequestMeta(&rec, defaultAgentID)
	case "system":
		return p.handleSystem(&rec, defaultAgentID)
	case "user":
		return p.handleUser(&rec, defaultAgentID)
	case "assistant":
		return p.handleAssistant(&rec, defaultAgentID)
	}
	return nil
}

func (p *claudeHistoryParser) recordAPIRequestMeta(rec *claudeTranscriptLine, defaultAgentID string) {
	if rec.ID == "" {
		return
	}
	var params struct {
		Model               string          `json:"model"`
		System              json.RawMessage `json:"system"`
		Tools               json.RawMessage `json:"tools"`
		CompactionThreshold int64           `json:"compaction_threshold"`
		OutputConfig        struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
	}
	_ = json.Unmarshal(rec.Params, &params)
	meta := claudeAPIRequestMeta{
		QuerySource:         rec.QuerySource,
		Effort:              params.OutputConfig.Effort,
		Model:               params.Model,
		SystemBytes:         int64(len(bytes.TrimSpace(params.System))),
		ToolsBytes:          int64(len(bytes.TrimSpace(params.Tools))),
		CompactionThreshold: params.CompactionThreshold,
	}
	if len(p.apiReqs) >= 512 {
		clear(p.apiReqs)
	}
	p.apiReqs[rec.ID] = meta
	if !contexttelemetry.IsAuxiliaryPurpose(rec.QuerySource) {
		agentID := cmp.Or(rec.AgentID, defaultAgentID)
		p.bytes.SetSystem(agentID, meta.SystemBytes)
		if meta.ToolsBytes > 0 && p.bytes.Snapshot(agentID).ToolsBytes == 0 {
			p.bytes.AddTools(agentID, meta.ToolsBytes)
		}
	}
}

func (p *claudeHistoryParser) handleUser(rec *claudeTranscriptLine, defaultAgentID string) error {
	if len(rec.Message) == 0 {
		return nil
	}
	var msg claudeMessageEnvelope
	if json.Unmarshal(rec.Message, &msg) != nil {
		return nil
	}
	ts := parseClaudeTime(rec.Timestamp)
	sid := cmp.Or(p.sessionID, rec.SessionID)
	agentID := cmp.Or(rec.AgentID, defaultAgentID)
	if rec.IsCompactSummary {
		_, n := extractClaudeTextBytes(msg.Content)
		p.bytes.AddSummary(agentID, n)
		return nil
	}
	if rec.IsMeta || rec.IsVisibleInTranscriptOnly {
		text, n := extractClaudeTextBytes(msg.Content)
		p.bytes.AddMessages(agentID, n)
		return p.emitPromptSkills(rec.Cwd, rec.GitBranch, sid, agentID, p.promptID, text, ts, true)
	}
	if rec.PromptID != "" {
		p.promptID = rec.PromptID
	}

	raw := bytes.TrimSpace(msg.Content)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil || strings.TrimSpace(text) == "" {
			return nil
		}
		if err := p.flushPendingCall(); err != nil {
			return err
		}
		p.bytes.AddMessages(agentID, int64(len(text)))
		return p.emitUserPrompt(rec, sid, agentID, text, ts)
	}
	if raw[0] != '[' {
		return nil
	}
	var blocks []claudeContentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var promptTexts []string
	for _, blk := range blocks {
		switch blk.Type {
		case "text":
			if strings.TrimSpace(blk.Text) != "" {
				promptTexts = append(promptTexts, blk.Text)
			}
		case "tool_result":
			if blk.ToolUseID == "" {
				continue
			}
			tool, seenTool := p.tools[blk.ToolUseID]
			delete(p.tools, blk.ToolUseID)
			if !seenTool || tool.Cwd != rec.Cwd {
				continue
			}
			promptID := cmp.Or(p.promptID, tool.PromptID)
			tAgent := cmp.Or(agentID, tool.AgentID)
			p.bytes.AddToolResult(tAgent, tool.Name, int64(len(bytes.TrimSpace(blk.Content))))
			denied := rec.PermissionDecision != nil && rec.PermissionDecision.Decision == "deny"
			var skillName string
			if !blk.IsError && !denied {
				var err error
				skillName, err = p.emitToolSkill(rec.Cwd, rec.GitBranch, sid, tAgent, promptID, blk.ToolUseID, tool, ts)
				if err != nil {
					return err
				}
			}
			if rec.PermissionDecision != nil && rec.PermissionDecision.Decision != "" {
				decRec := p.makeToolDecisionRecord(sid, tAgent, promptID, blk.ToolUseID, tool.Name, rec.PermissionDecision.Decision, rec.PermissionDecision.Source, ts)
				if err := p.appendToSegment(rec.Cwd, rec.GitBranch, decRec); err != nil {
					return err
				}
			}
			trRec := p.makeToolResultRecord(sid, tAgent, promptID, blk.ToolUseID, tool, blk, skillName, ts)
			if err := p.appendToSegment(rec.Cwd, rec.GitBranch, trRec); err != nil {
				return err
			}
		}
	}
	if len(promptTexts) > 0 {
		if err := p.flushPendingCall(); err != nil {
			return err
		}
		text := strings.Join(promptTexts, "\n")
		p.bytes.AddMessages(agentID, int64(len(text)))
		return p.emitUserPrompt(rec, sid, agentID, text, ts)
	}
	return nil
}

func (p *claudeHistoryParser) handleAssistant(rec *claudeTranscriptLine, defaultAgentID string) error {
	if len(rec.Message) == 0 {
		return nil
	}
	var msg claudeMessageEnvelope
	if json.Unmarshal(rec.Message, &msg) != nil {
		return nil
	}
	if msg.Model == "<synthetic>" && !rec.IsAPIErrorMessage {
		return nil
	}
	ts := parseClaudeTime(rec.Timestamp)
	sid := cmp.Or(p.sessionID, rec.SessionID)
	agentID := cmp.Or(rec.AgentID, defaultAgentID)
	callKey := cmp.Or(rec.RequestID, rec.RequestRef, msg.ID, rec.UUID)
	if callKey == "" {
		return nil
	}
	if msg.Model != "" {
		if err := p.startNativeTurns(); err != nil {
			return err
		}
	}
	if p.pending != nil && (p.pending.key != callKey || p.pending.cwd != rec.Cwd) {
		if err := p.flushPendingCall(); err != nil {
			return err
		}
	}
	meta := p.apiReqs[rec.RequestRef]
	if p.pending == nil {
		p.pending = &claudePendingCall{
			key:                 callKey,
			cwd:                 rec.Cwd,
			branch:              rec.GitBranch,
			sessionID:           sid,
			agentID:             agentID,
			promptID:            p.promptID,
			requestID:           rec.RequestID,
			requestRef:          rec.RequestRef,
			messageID:           msg.ID,
			model:               cmp.Or(msg.Model, meta.Model),
			effort:              cmp.Or(rec.Effort, rec.PerTurnEffort, meta.Effort),
			querySource:         cmp.Or(rec.QuerySource, meta.QuerySource),
			isSidechain:         rec.IsSidechain,
			compactionThreshold: meta.CompactionThreshold,
			isAPIError:          rec.IsAPIErrorMessage,
			costUSD:             rec.CostUSD,
			durationMs:          rec.DurationMs,
			at:                  ts,
			preSnap:             p.bytes.Snapshot(agentID),
		}
	}
	return p.mergeAssistantChunk(p.pending, rec, &msg, ts)
}

func (p *claudeHistoryParser) mergeAssistantChunk(c *claudePendingCall, rec *claudeTranscriptLine, msg *claudeMessageEnvelope, ts time.Time) error {
	c.requestID = cmp.Or(c.requestID, rec.RequestID)
	c.branch = cmp.Or(c.branch, rec.GitBranch)
	c.requestRef = cmp.Or(c.requestRef, rec.RequestRef)
	c.messageID = cmp.Or(c.messageID, msg.ID)
	c.model = cmp.Or(msg.Model, c.model)
	c.effort = cmp.Or(rec.Effort, rec.PerTurnEffort, c.effort)
	c.querySource = cmp.Or(rec.QuerySource, c.querySource)
	if rec.IsSidechain {
		c.isSidechain = true
	}
	if rec.IsAPIErrorMessage {
		c.isAPIError = true
	}
	if rec.CostUSD != nil {
		c.costUSD = rec.CostUSD
	}
	if rec.DurationMs != nil {
		c.durationMs = rec.DurationMs
	}
	if !ts.IsZero() {
		c.at = ts
	}
	if msg.StopReason != "" {
		c.stopReason = msg.StopReason
	}
	if u := msg.Usage; u != nil {
		if !c.hasUsage || msg.StopReason != "" || u.OutputTokens >= c.outputTokens {
			c.hasUsage = true
			c.inputTokens = u.InputTokens
			c.outputTokens = u.OutputTokens
			c.cacheRead = u.CacheReadInputTokens
			c.cacheCreation = u.CacheCreationInputTokens
			if u.Speed != "" {
				c.speed = u.Speed
			}
			if u.CacheCreation != nil {
				c.cache5m = u.CacheCreation.Ephemeral5mInputTokens
				c.cache1h = u.CacheCreation.Ephemeral1hInputTokens
			}
		}
	}

	raw := bytes.TrimSpace(msg.Content)
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var blocks []claudeContentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	for _, blk := range blocks {
		switch blk.Type {
		case "text":
			if strings.TrimSpace(blk.Text) != "" {
				c.textParts = append(c.textParts, blk.Text)
				c.textUUID = cmp.Or(rec.UUID, c.textUUID)
				c.textAt = ts
				c.msgBytes += int64(len(blk.Text))
			}
		case "thinking":
			c.msgBytes += int64(len(blk.Thinking))
		case "tool_use":
			inputJSON := compactRawJSON(blk.Input)
			c.toolBytes += int64(len(inputJSON))
			if blk.ID != "" {
				if len(p.tools) >= 1024 {
					clear(p.tools)
				}
				p.tools[blk.ID] = claudePendingTool{
					Name:      blk.Name,
					InputJSON: inputJSON,
					Cwd:       c.cwd,
					At:        ts,
					PromptID:  c.promptID,
					AgentID:   c.agentID,
				}
			}
		}
	}
	return nil
}
