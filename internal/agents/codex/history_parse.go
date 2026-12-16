package codex

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/historyresult"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type codexHistoryParser struct {
	admitPath             historyresult.AdmitPath
	unsafeLine, untrusted bool
	continuation          continuationState
	wrapperID             string
	refusedCalls          map[[32]byte]bool
	promptOnlyCalls       map[string]bool
	resultBytes           int
	sessionID             string
	includeSupplemental   bool
	scanOnly              bool
	emit                  func(agents.HistorySegment) error
	disableScanCache      func()
	observeOrigin         func(string, string)
	allowParent           func(string) bool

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

	pendingCalls map[string]codexPendingCall
	closedCalls  map[[32]byte]bool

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
		closedCalls:         map[[32]byte]bool{},
	}
}

type codexRolloutLine struct {
	Timestamp string                  `json:"timestamp"`
	Type      string                  `json:"type"`
	Payload   historyresult.LineToken `json:"payload"`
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
		case "response_item":
			p.rejectSkippedResponse(rec.Payload)
		}
		return nil
	}
	var ts time.Time
	if !p.scanOnly {
		ts = parseCodexTime(rec.Timestamp)
	}
	p.unsafeLine = !p.scanOnly && !historyresult.Unambiguous(line)
	if !p.scanOnly && rec.Type == "turn_context" && !p.trustedContext(rec.Payload) {
		p.untrusted = true
		p.rejectNested(true)
	}
	payload := json.RawMessage(rec.Payload)
	switch rec.Type {
	case "session_meta":
		return p.handleSessionMeta(payload, ts)
	case "turn_context":
		return p.handleTurnContext(payload)
	case "token_usage_record":
		return p.handleTokenUsageRecord(payload, ts)
	case "compacted":
		return p.handleCompacted(payload, ts)
	case "event_msg":
		return p.handleEventMsg(payload, ts)
	case "response_item":
		return p.handleResponseItem(payload, ts, offset)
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
		resultOrigin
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
			Type             string        `json:"type"`
			ID               string        `json:"id"`
			Status           string        `json:"status"`
			Trigger          string        `json:"trigger"`
			PreTokens        int64         `json:"pre_tokens"`
			PostTokens       int64         `json:"post_tokens"`
			Cwd              string        `json:"cwd"`
			Command          []string      `json:"command"`
			ExitCode         *int64        `json:"exit_code"`
			FormattedOutput  commandOutput `json:"formatted_output"`
			AggregatedOutput commandOutput `json:"aggregated_output"`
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
	err := json.Unmarshal(raw, &pl)
	if err == nil && pl.Item != nil && (pl.Item.FormattedOutput.invalid || pl.Item.AggregatedOutput.invalid) {
		err = errors.New("invalid Codex command output")
	}
	if err != nil {
		var event struct {
			Type string `json:"type"`
		}
		if pl.Item != nil {
			p.rejectObservation(pl.Item.ID)
		} else {
			p.rejectObservation("")
		}
		if json.Unmarshal(raw, &event) != nil || event.Type == "thread_settings_applied" {
			return err
		}
		return nil
	}
	p.updateContextWindow(pl.ContextWindow, pl.AutoCompactLimit)
	switch pl.Type {
	case "thread_settings_applied":
		if !p.scanOnly && (p.unsafeLine || !pl.matches(p.sessionID)) {
			p.untrusted = true
			p.rejectNested(true)
		}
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
		case "CommandExecution":
			item := pl.Item
			call, paired := p.pendingCalls[item.ID]
			if !paired {
				call.Name = "exec_command"
				call.withheld = p.refusedCall(item.ID)
			}
			allowed := !p.scanOnly && call.matchesCommand() && !refused(item.Status) && p.admitResult(call, pl.resultOrigin, item.Cwd)
			if !p.acceptCommand(item.ID, pl.TurnID, item.Cwd) {
				p.rejectObservation(item.ID)
				return nil
			}
			if !p.closeCall(item.ID) {
				if !p.scanOnly {
					p.rejectNested(true)
				}
				return nil
			}
			token := selectedOutput(item.FormattedOutput.token, item.AggregatedOutput.token)
			p.resultBytes += len(token)
			if p.scanOnly {
				return p.emitScanRecord(ts)
			}
			argsJSON, _ := json.Marshal(map[string]any{"cmd": strings.Join(item.Command, " ")})
			var out string
			if token != nil {
				if err := json.Unmarshal(token, &out); err != nil {
					return err
				}
			}
			success := item.Status == "completed"
			if item.ExitCode != nil {
				success = *item.ExitCode == 0
				if token == nil {
					out = fmt.Sprintf("Process exited with code %d", *item.ExitCode)
				}
			}
			var durMs int64 = -1
			if pl.Item.Duration != nil {
				durMs = pl.Item.Duration.Secs*1000 + pl.Item.Duration.Nanos/1e6
			}
			p.bytes.AddTools("", int64(len(argsJSON)))
			p.bytes.AddToolResult("", "exec_command", int64(len(out)))
			call.Name = "exec_command"
			out = p.authorizedText(call, allowed, success, out)
			return p.emitToolResult(pl.Item.ID, "exec_command", string(argsJSON), out, success, durMs, p.traceBytes, ts)
		}
	}
	return nil
}

func (p *codexHistoryParser) handleResponseItem(raw json.RawMessage, ts time.Time, offset int64) error {
	var pl struct {
		resultOrigin
		Type      string                  `json:"type"`
		Role      string                  `json:"role"`
		ID        string                  `json:"id"`
		Phase     string                  `json:"phase"`
		CallID    string                  `json:"call_id"`
		Name      string                  `json:"name"`
		Input     string                  `json:"input"`
		Arguments string                  `json:"arguments"`
		Output    historyresult.LineToken `json:"output"`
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
		p.rejectObservation(pl.CallID)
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
		p.openTool(pl.CallID, pl.Name, pl.Input, true, pl.resultOrigin, ts)
	case "function_call":
		p.openTool(pl.CallID, pl.Name, pl.Arguments, false, pl.resultOrigin, ts)
	case "custom_tool_call_output", "function_call_output":
		return p.pairedOutput(pl.CallID, pl.Type == "custom_tool_call_output", pl.Output, pl.resultOrigin, ts)
	}
	return nil
}
