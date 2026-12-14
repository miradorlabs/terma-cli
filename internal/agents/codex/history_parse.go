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

	metaTime      time.Time
	metaCwd       string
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
	traceID         string
	traceBytes      []byte
	seenUsageRecord bool
	lastTotalTokens int64
	lastPromptTurn  string
	lastPromptText  string
	lastEventNanos  map[string]uint64

	pendingCalls  map[string]codexPendingCall
	priorCwdCalls map[string]bool
	emittedCalls  map[string]bool

	segStarted     bool
	segCwd         string
	segHasStart    bool
	segCount       int
	segNative      []*logspb.LogRecord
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
		priorCwdCalls:       map[string]bool{},
		emittedCalls:        map[string]bool{},
	}
}

type codexRolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

func (p *codexHistoryParser) handleLine(line []byte, offset int64) error {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return nil
	}
	var rec codexRolloutLine
	if err := json.Unmarshal(line, &rec); err != nil {
		if rec.Type == "session_meta" || bytes.Contains(line, []byte(`"session_meta"`)) {
			return err
		}
		return nil
	}
	var ts time.Time
	if !p.scanOnly {
		ts = parseCodexTime(rec.Timestamp)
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
		Type             string `json:"type"`
		TurnID           string `json:"turn_id"`
		TraceID          string `json:"trace_id"`
		Message          string `json:"message"`
		Trigger          string `json:"trigger"`
		Reason           string `json:"reason"`
		Auto             *bool  `json:"auto"`
		PreTokens        int64  `json:"pre_tokens"`
		TokensBefore     int64  `json:"tokens_before"`
		PostTokens       int64  `json:"post_tokens"`
		TokensAfter      int64  `json:"tokens_after"`
		ContextWindow    int64  `json:"model_context_window"`
		AutoCompactLimit int64  `json:"model_auto_compact_token_limit"`
		StartedAtMs      int64  `json:"started_at_ms"`
		CompletedAtMs    int64  `json:"completed_at_ms"`
		ThreadSettings   struct {
			Cwd             string `json:"cwd"`
			Model           string `json:"model"`
			ReasoningEffort string `json:"reasoning_effort"`
		} `json:"thread_settings"`
		Info *struct {
			ModelContextWindow int64              `json:"model_context_window"`
			AutoCompactLimit   int64              `json:"model_auto_compact_token_limit"`
			TotalTokenUsage    *codexUsageNumbers `json:"total_token_usage"`
			LastTokenUsage     *codexUsageNumbers `json:"last_token_usage"`
		} `json:"info"`
		Item *struct {
			Type             string   `json:"type"`
			ID               string   `json:"id"`
			Status           string   `json:"status"`
			Trigger          string   `json:"trigger"`
			PreTokens        int64    `json:"pre_tokens"`
			PostTokens       int64    `json:"post_tokens"`
			Command          []string `json:"command"`
			ExitCode         *int64   `json:"exit_code"`
			FormattedOutput  string   `json:"formatted_output"`
			AggregatedOutput string   `json:"aggregated_output"`
			Duration         *struct {
				Secs  int64 `json:"secs"`
				Nanos int64 `json:"nanos"`
			} `json:"duration"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"item"`
	}
	if json.Unmarshal(raw, &pl) != nil {
		return nil
	}
	p.updateContextWindow(pl.ContextWindow, pl.AutoCompactLimit)
	switch pl.Type {
	case "thread_settings_applied":
		if pl.ThreadSettings.Cwd != "" {
			if err := p.setCwd(pl.ThreadSettings.Cwd); err != nil {
				return err
			}
		}
		if pl.ThreadSettings.Model != "" {
			p.model = pl.ThreadSettings.Model
			p.firstModel = cmp.Or(p.firstModel, p.model)
		}
		if pl.ThreadSettings.ReasoningEffort != "" {
			p.effort = pl.ThreadSettings.ReasoningEffort
			p.firstEffort = cmp.Or(p.firstEffort, p.effort)
		}
	case "task_started", "turn_started":
		if pl.TurnID != p.turnID {
			if err := p.flushPendingCompaction(); err != nil {
				return err
			}
			p.turnID, p.traceID, p.traceBytes, p.compactedInTurn = "", "", nil, false
			if len(p.emittedCalls) > 256 {
				clear(p.emittedCalls)
			}
			if len(p.priorCwdCalls) > 256 {
				clear(p.priorCwdCalls)
			}
			if hookrun.EvidenceLabel.MatchString(pl.TurnID) {
				p.turnID = pl.TurnID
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
		clear(p.pendingCalls)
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
		case "CommandExecution":
			if pl.Item.ID == "" || p.emittedCalls[pl.Item.ID] {
				return nil
			}
			p.emittedCalls[pl.Item.ID] = true
			if p.scanOnly {
				return p.emitScanRecord(ts)
			}
			argsJSON, _ := json.Marshal(map[string]any{"cmd": strings.Join(pl.Item.Command, " ")})
			out := cmp.Or(pl.Item.FormattedOutput, pl.Item.AggregatedOutput)
			success := pl.Item.Status == "completed"
			if pl.Item.ExitCode != nil {
				success = *pl.Item.ExitCode == 0
				if out == "" {
					out = fmt.Sprintf("Process exited with code %d", *pl.Item.ExitCode)
				}
			}
			var durMs int64 = -1
			if pl.Item.Duration != nil {
				durMs = pl.Item.Duration.Secs*1000 + pl.Item.Duration.Nanos/1e6
			}
			p.bytes.AddTools("", int64(len(argsJSON)))
			p.bytes.AddToolResult("", "exec_command", int64(len(out)))
			return p.emitToolResult(pl.Item.ID, "exec_command", string(argsJSON), out, success, durMs, p.traceBytes, ts)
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
	case "custom_tool_call":
		if !p.scanOnly {
			p.bytes.AddTools("", int64(len(pl.Input)))
		}
		if pl.CallID != "" {
			args := ""
			if !p.scanOnly || contexttelemetry.MayCarryToolSkill(pl.Name) {
				args = pl.Input
			}
			p.pendingCalls[pl.CallID] = codexPendingCall{Name: pl.Name, Arguments: args, Cwd: p.cwd, At: ts, TraceID: p.traceBytes}
		}
	case "function_call":
		if !p.scanOnly {
			p.bytes.AddTools("", int64(len(pl.Arguments)))
		}
		if pl.CallID != "" {
			args := ""
			if !p.scanOnly || contexttelemetry.MayCarryToolSkill(pl.Name) {
				args = pl.Arguments
			}
			p.pendingCalls[pl.CallID] = codexPendingCall{Name: pl.Name, Arguments: args, Cwd: p.cwd, At: ts, TraceID: p.traceBytes}
		}
	case "custom_tool_call_output", "function_call_output":
		if pl.CallID == "" || p.emittedCalls[pl.CallID] {
			return nil
		}
		p.emittedCalls[pl.CallID] = true
		call, hadCall := p.pendingCalls[pl.CallID]
		delete(p.pendingCalls, pl.CallID)
		if p.priorCwdCalls[pl.CallID] || !hadCall || call.Cwd != p.cwd {
			delete(p.priorCwdCalls, pl.CallID)
			return nil
		}
		if p.scanOnly {
			p.ensureSegment(ts)
			if contexttelemetry.MayCarryToolSkill(call.Name) {
				if _, ok := contexttelemetry.ExtractToolSkill(call.Name, call.Arguments); ok {
					out := decodeCodexOutput(pl.Output)
					if codexOutputSuccess(pl.Output, out) {
						p.segCount++
					}
				}
			}
			p.segCount++
			return p.maybeFlushSegmentChunk()
		}
		out := decodeCodexOutput(pl.Output)
		p.bytes.AddToolResult("", call.Name, int64(len(out)))
		success := codexOutputSuccess(pl.Output, out)
		durMs := int64(-1)
		if !call.At.IsZero() && !ts.IsZero() && !ts.Before(call.At) {
			durMs = ts.Sub(call.At).Milliseconds()
		}
		trace := call.TraceID
		if len(trace) == 0 {
			trace = p.traceBytes
		}
		return p.emitToolResult(pl.CallID, call.Name, call.Arguments, out, success, durMs, trace, ts)
	}
	return nil
}
