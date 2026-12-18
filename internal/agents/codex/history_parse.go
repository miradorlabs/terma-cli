package codex

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type codexHistoryParser struct {
	sessionID           string
	includeSupplemental bool
	scanOnly            bool
	emit                func(agents.HistorySegment) error
	disableScanCache    func()
	observeOrigin       func(string, string)
	allowParent         func(string) bool

	hasMeta       bool
	metaTime      time.Time
	metaCwd       string
	checkout      codexCheckout
	metaRepoURL   string
	metaBranch    string
	originator    string
	cliVersion    string
	modelProvider string
	firstModel    string
	firstEffort   string

	parentSessionID     string
	identity            contexttelemetry.AgentIdentity
	isAuxiliary         bool
	contextWindow       int64
	compactionThreshold int64
	compactedInTurn     bool
	pendingCompaction   *codexPendingCompaction
	bytes               contexttelemetry.ByteTracker

	cwd             string
	model           string
	effort          string
	turnID          string
	turnMoved       bool
	awaitingContext bool
	traceID         string
	traceBytes      []byte
	seenUsageRecord bool
	lastTotalTokens int64
	lastPromptTurn  string
	lastPromptText  string
	lastEventNanos  map[string]uint64

	itemSeq             int
	itemCwd             string
	wrapperLocation     *codexWrapperLocation
	singleLocationSince int
	command             *codexCommandPreview
	pendingCalls        map[string]codexPendingCall
	closedCalls         map[[32]byte]bool

	segStarted     bool
	segCwd         string
	segHasStart    bool
	segCount       int
	segNative      []*logspb.LogRecord
	segGit         []agents.HistoryGit
	segSupplements []*logspb.LogRecord
	multiCwd       bool
	emittedAny     bool
	readTitle      func() (threadTitle, bool)
}

func newCodexHistoryParser(sessionID string, includeSupplemental, scanOnly bool, emit func(agents.HistorySegment) error) *codexHistoryParser {
	return &codexHistoryParser{
		sessionID:           sessionID,
		includeSupplemental: includeSupplemental,
		scanOnly:            scanOnly,
		emit:                emit,
		originator:          codexDefaultOrigin,
		modelProvider:       codexDefaultProv,
		lastEventNanos:      map[string]uint64{},
		pendingCalls:        map[string]codexPendingCall{},
		closedCalls:         map[[32]byte]bool{},
	}
}

type codexRolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

func (p *codexHistoryParser) handleLine(line []byte, offset int64) error {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil
	}
	if line[0] != '{' {
		return fmt.Errorf("invalid Codex rollout record at offset %d", offset)
	}
	var rec codexRolloutLine
	if err := json.Unmarshal(line, &rec); err != nil {
		switch rec.Type {
		case "", "session_meta", "turn_context", "event_msg":
			return err
		}
		return nil
	}
	var ts time.Time
	if !p.scanOnly {
		ts = parseCodexTime(rec.Timestamp)
	}
	if rec.Type != "response_item" {
		if err := p.selectSegment(p.cwd); err != nil {
			return err
		}
	}
	switch rec.Type {
	case "session_meta":
		return p.handleSessionMeta(rec.Payload, ts)
	case "turn_context":
		return p.handleTurnContext(rec.Payload)
	case "token_usage_record":
		return p.handleTokenUsageRecord(rec.Payload, ts)
	case "compacted":
		return p.handleCompacted(rec.Payload, ts)
	case "event_msg":
		return p.handleEventMsg(rec.Payload, ts)
	case "response_item":
		return p.handleResponseItem(rec.Payload, ts, offset)
	}
	return nil
}

func (p *codexHistoryParser) handleTokenUsageRecord(raw json.RawMessage, ts time.Time) error {
	var pl struct {
		Usage *codexUsageNumbers `json:"usage"`
	}
	if json.Unmarshal(raw, &pl) != nil || pl.Usage == nil {
		return nil
	}
	p.seenUsageRecord = true
	return p.emitModelCall(*pl.Usage, ts)
}

func (p *codexHistoryParser) handleEventMsg(raw json.RawMessage, ts time.Time) error {
	var pl struct {
		Type             string          `json:"type"`
		TurnID           string          `json:"turn_id"`
		TraceID          string          `json:"trace_id"`
		Message          string          `json:"message"`
		Trigger          string          `json:"trigger"`
		Reason           string          `json:"reason"`
		Auto             *bool           `json:"auto"`
		PreTokens        int64           `json:"pre_tokens"`
		TokensBefore     int64           `json:"tokens_before"`
		PostTokens       int64           `json:"post_tokens"`
		TokensAfter      int64           `json:"tokens_after"`
		ContextWindow    int64           `json:"model_context_window"`
		AutoCompactLimit int64           `json:"model_auto_compact_token_limit"`
		StartedAtMs      int64           `json:"started_at_ms"`
		CompletedAtMs    int64           `json:"completed_at_ms"`
		ThreadSettings   json.RawMessage `json:"thread_settings"`
		Info             *struct {
			ModelContextWindow int64              `json:"model_context_window"`
			AutoCompactLimit   int64              `json:"model_auto_compact_token_limit"`
			TotalTokenUsage    *codexUsageNumbers `json:"total_token_usage"`
			LastTokenUsage     *codexUsageNumbers `json:"last_token_usage"`
		} `json:"info"`
		Item *struct {
			Type       string `json:"type"`
			ID         string `json:"id"`
			Status     string `json:"status"`
			Trigger    string `json:"trigger"`
			PreTokens  int64  `json:"pre_tokens"`
			PostTokens int64  `json:"post_tokens"`
			Cwd        string `json:"cwd"`
			codexCommand
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &pl); err != nil {
		var event struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &event) != nil || event.Type == "thread_settings_applied" {
			return err
		}
		return nil
	}
	p.updateContextWindow(pl.ContextWindow, pl.AutoCompactLimit)
	switch pl.Type {
	case "thread_settings_applied":
		return p.handleThreadSettings(pl.ThreadSettings)
	case "task_started", "turn_started":
		if pl.TurnID != p.turnID {
			if err := p.flushPendingCompaction(); err != nil {
				return err
			}
			p.turnID, p.traceID, p.traceBytes, p.compactedInTurn = "", "", nil, false
			if hookrun.EvidenceLabel.MatchString(pl.TurnID) {
				p.turnID = pl.TurnID
				p.turnMoved = false
				p.awaitingContext = true
			}
		}
		if spool.ValidTraceID(pl.TraceID) {
			p.traceID = pl.TraceID
			p.traceBytes, _ = hex.DecodeString(pl.TraceID)
		}
	case "task_complete", "turn_complete", "turn_aborted":
		if err := p.flushPendingCompaction(); err != nil {
			return err
		}
		p.turnID, p.traceID, p.traceBytes, p.compactedInTurn = "", "", nil, false
		p.retireCalls()
	case "user_message":
		if strings.TrimSpace(pl.Message) != "" {
			return p.emitUserPrompt(pl.Message, ts)
		}
	case "context_compacted":
		trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(pl.Trigger, pl.Reason), pl.Auto)
		p.recordCompaction("", trigger, cmp.Or(pl.PreTokens, pl.TokensBefore), cmp.Or(pl.PostTokens, pl.TokensAfter), 0, 0, ts)
		return nil
	case "token_count":
		if pl.Info != nil {
			p.updateContextWindow(pl.Info.ModelContextWindow, pl.Info.AutoCompactLimit)
		}
		if p.seenUsageRecord || pl.Info == nil || pl.Info.LastTokenUsage == nil {
			return nil
		}
		if pl.Info.TotalTokenUsage != nil {
			if pl.Info.TotalTokenUsage.TotalTokens <= p.lastTotalTokens {
				return nil
			}
			p.lastTotalTokens = pl.Info.TotalTokenUsage.TotalTokens
		}
		return p.emitModelCall(*pl.Info.LastTokenUsage, ts)
	case "item_completed":
		if pl.Item == nil {
			return nil
		}
		switch pl.Item.Type {
		case "ContextCompaction":
			_, durMs, hasDur := codexItemTiming(pl.StartedAtMs, pl.CompletedAtMs)
			if !hasDur {
				durMs = 0
			}
			trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(pl.Item.Trigger, pl.Trigger, pl.Reason), pl.Auto)
			p.recordCompaction(pl.Item.ID, trigger, cmp.Or(pl.Item.PreTokens, pl.PreTokens), cmp.Or(pl.Item.PostTokens, pl.PostTokens), durMs, 0, ts)
			return nil
		case "UserMessage":
			if pl.TurnID != "" && pl.TurnID != p.turnID {
				return nil
			}
			var b strings.Builder
			for _, c := range pl.Item.Content {
				if c.Text != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(c.Text)
				}
			}
			if text := b.String(); strings.TrimSpace(text) != "" {
				return p.emitUserPrompt(text, ts)
			}
		case "FileChange", "CommandExecution", "McpToolCall":
			item := pl.Item
			if item.Type == "FileChange" && item.Status != "completed" && item.Status != "failed" && item.Status != "declined" {
				return nil
			}
			call, direct := p.pendingCalls[item.ID]
			if item.Type == "McpToolCall" && (direct || item.Status != "completed" && item.Status != "failed") {
				return nil
			}
			if ok, err := p.placeItem(item.ID, pl.TurnID, item.Cwd, ts); err != nil || !ok {
				if err == nil && !p.scanOnly && p.wrapperLocation != nil && p.itemCwd == p.cwd &&
					item.Type == "CommandExecution" && item.Status == "completed" && item.ExitCode != nil && *item.ExitCode == 0 {
					p.addCommit(codexCommandText(item.Command), "", ts)
					return p.maybeFlushSegmentChunk()
				}
				return err
			}
			if p.scanOnly {
				return p.emitScanRecord(ts)
			}
			_, ms, timed := codexItemTiming(pl.StartedAtMs, pl.CompletedAtMs)
			if !timed {
				ms = -1
			}
			switch item.Type {
			case "FileChange":
				return p.emitFileChange(raw, item.ID, item.Status, call, ms, ts)
			case "McpToolCall":
				return p.emitMCP(raw, item.ID, item.Status, ms, ts)
			}
			return p.emitCommand(item.ID, item.Status, item.codexCommand, call, ts)
		}
	}
	return nil
}

func (p *codexHistoryParser) handleResponseItem(raw json.RawMessage, ts time.Time, offset int64) error {
	var pl struct {
		Type      string          `json:"type"`
		Role      string          `json:"role"`
		ID        string          `json:"id"`
		Phase     string          `json:"phase"`
		CallID    string          `json:"call_id"`
		Name      string          `json:"name"`
		Input     string          `json:"input"`
		Arguments string          `json:"arguments"`
		Output    json.RawMessage `json:"output"`
		Content   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Summary []struct {
			Text string `json:"text"`
		} `json:"summary"`
		InternalMeta *struct {
			ContentItemKinds []string `json:"content_item_kinds"`
		} `json:"internal_chat_message_metadata_passthrough"`
	}
	if json.Unmarshal(raw, &pl) != nil {
		return nil
	}
	if err := p.selectResponseSegment(pl.Type, pl.CallID); err != nil {
		return err
	}
	switch pl.Type {
	case "reasoning":
		if !p.scanOnly {
			for _, s := range pl.Summary {
				p.bytes.AddMessages("", int64(len(s.Text)))
			}
		}
	case "message":
		switch pl.Role {
		case "developer", "system":
			text := joinCodexText(pl.Content, "input_text")
			if !p.scanOnly {
				p.bytes.SetSystem("", int64(len(text)))
			}
			return p.emitPromptSkills(text, ts)
		case "user":
			text := joinCodexText(pl.Content, "input_text")
			if strings.TrimSpace(text) == "" {
				return nil
			}
			if !isCodexUserPrompt(text, pl.InternalMeta != nil, kindsOf(pl.InternalMeta)) {
				if !p.scanOnly {
					p.bytes.AddMessages("", int64(len(text)))
				}
				return p.emitPromptSkills(text, ts)
			}
			return p.emitUserPrompt(text, ts)
		case "assistant":
			if p.scanOnly && !p.includeSupplemental {
				return nil
			}
			text := joinCodexText(pl.Content, "output_text")
			if !p.scanOnly {
				p.bytes.AddMessages("", int64(len(text)))
			}
			if !p.includeSupplemental || strings.TrimSpace(text) == "" {
				return nil
			}
			if p.scanOnly {
				p.lastPromptText = ""
				return p.emitScanRecord(ts)
			}
			msgID := pl.ID
			if !hookrun.EvidenceLabel.MatchString(msgID) {
				msgID = fundingHash(fmt.Sprintf("%s:%d", p.sessionID, offset))
			}
			phase := ""
			if hookrun.EvidenceLabel.MatchString(pl.Phase) {
				phase = pl.Phase
			}
			return p.emitAssistantReply(msgID, text, phase, ts)
		}
	case "custom_tool_call", "function_call":
		p.awaitingContext = false
		args := pl.Arguments
		if pl.Type == "custom_tool_call" {
			args = pl.Input
		}
		if !p.scanOnly {
			p.bytes.AddTools("", int64(len(args)))
		} else if !contexttelemetry.MayCarryToolSkill(pl.Name) {
			args = ""
		}
		if pl.CallID != "" {
			p.pendingCalls[pl.CallID] = codexPendingCall{StartSeq: p.itemSeq, Name: pl.Name, Arguments: args, Cwd: p.cwd, At: ts, TraceID: p.traceBytes}
		}
	case "custom_tool_call_output", "function_call_output":
		call, hadCall := p.pendingCalls[pl.CallID]
		if !p.closeCall(pl.CallID) || !hadCall || call.Cwd != p.cwd {
			return nil
		}
		if p.scanOnly {
			p.ensureSegment(ts)
			if contexttelemetry.MayCarryToolSkill(call.Name) {
				if _, ok := contexttelemetry.ExtractToolSkill(call.Name, call.Arguments); ok {
					out := decodeCodexOutput(pl.Output, call.Name)
					if codexToolSuccess(call.Name, pl.Output, out) {
						p.segCount++
					}
				}
			}
			p.segCount++
			return p.maybeFlushSegmentChunk()
		}
		out := decodeCodexOutput(pl.Output, call.Name)
		p.bytes.AddToolResult("", call.Name, int64(len(out)))
		p.completeCommand(pl.CallID, out)
		success := codexToolSuccess(call.Name, pl.Output, out)
		if success && call.Name == "exec_command" {
			p.recordCommit(call.Arguments, out, ts)
		}
		durMs := int64(-1)
		if !call.At.IsZero() && !ts.IsZero() && !ts.Before(call.At) {
			durMs = ts.Sub(call.At).Milliseconds()
		}
		if call.Name == "apply_patch" && strings.HasPrefix(out, "apply_patch verification failed:") {
			success, durMs = false, 0
		}
		trace := call.TraceID
		if len(trace) == 0 {
			trace = p.traceBytes
		}
		return p.emitToolResult(pl.CallID, call.Name, call.Arguments, out, codexContentLimit, success, durMs, trace, ts)
	}
	return nil
}
