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
	"github.com/miradorlabs/terma-cli/internal/agents/internal/historyresult"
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
	hasText             bool
	textParts           []string
	preSnap             contexttelemetry.CategoryBytes
	msgBytes            int64
	toolBytes           int64
}

type claudeHistoryParser struct {
	admitPath         historyresult.AdmitPath
	closed            map[[32]byte]bool
	resultBytes       int
	sessionID         string
	scanOnly          bool
	emit              func(agents.HistorySegment) error
	serviceName       string
	serviceVersion    string
	seq               int64
	promptID          string
	bytes             contexttelemetry.ByteTracker
	subagentMeta      map[string]contexttelemetry.AgentIdentity
	lastModel         map[string]string
	lastContextWindow map[string]int64

	apiReqs     map[string]claudeAPIRequestMeta
	tools       map[string]claudePendingTool
	pendingCmd  map[string]string
	afterCaveat map[string]bool
	pending     *claudePendingCall
	held        []claudeHeldPrompt
	heldSupp    []claudeHeldSupp
	native      bool

	unmarkedCopies bool

	segStarted  bool
	segCwd      string
	segBranch   string
	segCount    int
	suppCount   int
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
		pendingCmd:        map[string]string{},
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
	clear(p.pendingCmd)
	clear(p.afterCaveat)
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
	err := json.Unmarshal(line, &rec)
	if !p.scanOnly && deniedResult(&rec) && !p.copiedFromOtherSession(&rec) {
		p.rememberDenial(line, rec.Type)
	}
	if err != nil {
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

	if !p.scanOnly && (rec.Type == "assistant" || rec.Type == "user") {
		rec.unsafeResult = !historyresult.Unambiguous(line)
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

func (p *claudeHistoryParser) handleUser(rec *claudeTranscriptLine, defaultAgentID string) error {
	agentID := cmp.Or(rec.AgentID, defaultAgentID)
	if rec.Message.v == nil {
		p.setCaveat(agentID, false)
		return nil
	}
	msg := rec.Message.v
	var ts time.Time
	if !p.scanOnly {
		ts = parseClaudeTime(rec.Timestamp)
	}
	sid := cmp.Or(p.sessionID, rec.SessionID)
	if rec.IsCompactSummary {
		p.setCaveat(agentID, false)
		if !p.scanOnly {
			_, n := extractClaudeTextBytes(json.RawMessage(msg.Content))
			p.bytes.AddSummary(agentID, n)
		}
		return nil
	}
	if rec.IsMeta || rec.IsVisibleInTranscriptOnly {
		return p.handleMetaUser(rec, sid, agentID, json.RawMessage(msg.Content), ts)
	}
	if rec.PromptID != "" {
		p.promptID = rec.PromptID
	}
	afterCaveat := p.consumeCaveat(agentID)

	raw := bytes.TrimSpace(msg.Content)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		return p.handleUserRow(rec, sid, agentID, classifyClaudeUserString(raw, afterCaveat), ts)
	}
	if raw[0] != '[' {
		return nil
	}
	var blocks []claudeContentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var results []claudeResultBlock
	for i, blk := range blocks {
		if blk.Type != "tool_result" || blk.ToolUseID == "" {
			continue
		}
		tool, seenTool := p.tools[blk.ToolUseID]
		delete(p.tools, blk.ToolUseID)
		first := p.closeResult(blk.ToolUseID)
		if !seenTool || tool.Cwd != rec.Cwd {
			continue
		}
		promptID := cmp.Or(p.promptID, tool.PromptID)
		tAgent := cmp.Or(agentID, tool.AgentID)
		if !p.scanOnly {
			p.bytes.AddToolResult(tAgent, tool.Name, int64(blk.Content))
		}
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
			var decRec *logspb.LogRecord
			if !p.scanOnly {
				decRec = p.makeToolDecisionRecord(sid, tAgent, promptID, blk.ToolUseID, tool.Name, rec.PermissionDecision.Decision, rec.PermissionDecision.Source, ts)
			}
			if err := p.appendToSegment(rec.Cwd, rec.GitBranch, decRec); err != nil {
				return err
			}
		}
		var trRec *logspb.LogRecord
		if !p.scanOnly {
			var result string
			if first {
				result = p.resultText(rec, agentID, tool, &results, i)
			}
			trRec = p.makeToolResultRecord(sid, tAgent, promptID, blk.ToolUseID, tool, blk, skillName, result, ts)
		}
		if err := p.appendRecord(rec.Cwd, rec.GitBranch, trRec, int(blk.Content)); err != nil {
			return err
		}
	}
	return p.handleUserRow(rec, sid, agentID, classifyClaudeUserBlocks(blocks, afterCaveat), ts)
}

func (p *claudeHistoryParser) handleUserRow(rec *claudeTranscriptLine, sid, agentID string, row claudeUserRow, ts time.Time) error {
	if row.displayText == "" {
		if !p.scanOnly {
			p.bytes.AddMessages(agentID, row.rawBytes)
		}
		if row.sawBuiltin {
			p.holdBuiltinTurn(agentID)
		}
		return nil
	}
	if err := p.flushPendingCall(); err != nil {
		return err
	}
	if !p.scanOnly {
		p.bytes.AddMessages(agentID, row.rawBytes)
	}
	return p.emitUserPrompt(rec, sid, agentID, row, ts)
}

func (p *claudeHistoryParser) handleAssistant(rec *claudeTranscriptLine, defaultAgentID string) error {
	agentID := cmp.Or(rec.AgentID, defaultAgentID)
	p.setCaveat(agentID, false)
	if rec.Message.v == nil {
		return nil
	}
	msg := rec.Message.v
	if msg.Model == "<synthetic>" && !rec.IsAPIErrorMessage {
		return nil
	}
	var ts time.Time
	if !p.scanOnly {
		ts = parseClaudeTime(rec.Timestamp)
	}
	sid := cmp.Or(p.sessionID, rec.SessionID)
	delete(p.pendingCmd, agentID)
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
	return p.mergeAssistantChunk(p.pending, rec, msg, agentID, ts)
}

func (p *claudeHistoryParser) mergeAssistantChunk(c *claudePendingCall, rec *claudeTranscriptLine, msg *claudeMessageEnvelope, agentID string, ts time.Time) error {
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
				c.hasText = true
				if !p.scanOnly {
					c.textParts = append(c.textParts, blk.Text)
					c.textUUID = cmp.Or(rec.UUID, c.textUUID)
					c.textAt = ts
					c.msgBytes += int64(len(blk.Text))
				}
			}
		case "thinking":
			if !p.scanOnly {
				c.msgBytes += int64(len(blk.Thinking))
			}
		case "tool_use":
			var inputJSON string
			if !p.scanOnly {
				inputJSON = compactRawJSON(blk.Input)
				c.toolBytes += int64(len(inputJSON))
			} else if blk.ID != "" && contexttelemetry.MayCarryToolSkill(blk.Name) {
				inputJSON = compactRawJSON(blk.Input)
			}
			if blk.ID != "" {
				p.rememberTool(blk.ID, claudePendingTool{
					withheld:  rec.unsafeResult || deniedResult(rec) || agentID != c.agentID,
					Name:      blk.Name,
					InputJSON: inputJSON,
					Cwd:       c.cwd,
					At:        ts,
					PromptID:  c.promptID,
					AgentID:   c.agentID,
				})
			}
		}
	}
	return nil
}
