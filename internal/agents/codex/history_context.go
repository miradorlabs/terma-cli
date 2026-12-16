package codex

import (
	"cmp"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func (p *codexHistoryParser) unknownHistoryItem() {
	if p.onLoss != nil {
		p.onLoss()
	}
}

func (p *codexHistoryParser) decodePayload(raw json.RawMessage, v any) bool {
	err := json.Unmarshal(raw, v)
	if p.onLoss != nil && (err != nil || len(raw) == 0 || raw[0] != '{') {
		p.onLoss()
	}
	return err == nil
}

func (p *codexHistoryParser) handleTokenUsageRecord(raw json.RawMessage, ts time.Time) error {
	var pl struct {
		Usage *codexUsageNumbers `json:"usage"`
	}
	if !p.decodePayload(raw, &pl) || pl.Usage == nil {
		p.unknownHistoryItem()
		return nil
	}
	p.seenUsageRecord = true
	return p.emitModelCall(*pl.Usage, ts)
}

func (p *codexHistoryParser) handleSessionMeta(raw json.RawMessage, ts time.Time) error {
	var pl struct {
		ID               string          `json:"id"`
		SessionID        string          `json:"session_id"`
		Timestamp        string          `json:"timestamp"`
		Cwd              string          `json:"cwd"`
		Originator       string          `json:"originator"`
		CLIVersion       string          `json:"cli_version"`
		ModelProvider    string          `json:"model_provider"`
		Source           json.RawMessage `json:"source"`
		ContextWindow    int64           `json:"model_context_window"`
		AutoCompactLimit int64           `json:"model_auto_compact_token_limit"`
		Git              *struct {
			Branch        string `json:"branch"`
			RepositoryURL string `json:"repository_url"`
		} `json:"git"`
	}
	if json.Unmarshal(raw, &pl) != nil || string(raw) == "null" {
		return errors.New("invalid Codex session metadata")
	}
	if id := cmp.Or(pl.ID, pl.SessionID); session.ValidID(id) && p.sessionID == "" {
		p.sessionID = id
	}
	var repoURL, branch string
	if pl.Git != nil {
		repoURL, branch = pl.Git.RepositoryURL, pl.Git.Branch
	}
	if repoURL != "" && p.observeOrigin != nil {
		p.observeOrigin(pl.Cwd, repoURL)
	}
	prevURL, prevBranch := p.gitFor(pl.Cwd)
	if p.parentSessionID != "" && repoURL != prevURL {
		return errors.New("inconsistent Codex subagent repository")
	}
	if err := p.setLocation(pl.Cwd, repoURL != prevURL || branch != prevBranch); err != nil {
		return err
	}
	if err := p.applySessionSource(pl.Source); err != nil {
		return err
	}
	p.metaCwd, p.metaRepoURL, p.metaBranch = pl.Cwd, repoURL, branch
	p.checkout = independentCheckout
	p.hasMeta = true
	if !p.scanOnly {
		p.updateContextWindow(pl.ContextWindow, pl.AutoCompactLimit)
		if t := parseCodexTime(pl.Timestamp); !t.IsZero() {
			p.metaTime = t
		} else if !ts.IsZero() {
			p.metaTime = ts
		}
		if pl.Originator != "" {
			p.originator = pl.Originator
		}
		if pl.CLIVersion != "" {
			p.cliVersion = pl.CLIVersion
		}
		if pl.ModelProvider != "" {
			p.modelProvider = pl.ModelProvider
		}
	}
	return nil
}

func (p *codexHistoryParser) handleThreadSettings(raw json.RawMessage) error {
	if err := p.applyContextCwd(raw); err != nil {
		return err
	}
	var settings struct {
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoning_effort"`
	}
	if json.Unmarshal(raw, &settings) != nil {
		return nil
	}
	if settings.Model != "" {
		p.model = settings.Model
		p.firstModel = cmp.Or(p.firstModel, p.model)
	}
	if settings.ReasoningEffort != "" {
		p.effort = settings.ReasoningEffort
		p.firstEffort = cmp.Or(p.firstEffort, p.effort)
	}
	return nil
}

func (p *codexHistoryParser) handleTurnContext(raw json.RawMessage) error {
	if err := p.applyContextCwd(raw); err != nil {
		return err
	}
	var pl struct {
		TurnID            string `json:"turn_id"`
		Model             string `json:"model"`
		Effort            string `json:"effort"`
		ContextWindow     int64  `json:"model_context_window"`
		AutoCompactLimit  int64  `json:"model_auto_compact_token_limit"`
		CollaborationMode struct {
			Settings struct {
				Model           string `json:"model"`
				ReasoningEffort string `json:"reasoning_effort"`
			} `json:"settings"`
		} `json:"collaboration_mode"`
	}
	if !p.decodePayload(raw, &pl) {
		return nil
	}
	p.updateContextWindow(pl.ContextWindow, pl.AutoCompactLimit)
	if m := cmp.Or(pl.Model, pl.CollaborationMode.Settings.Model); m != "" {
		p.model = m
		p.firstModel = cmp.Or(p.firstModel, m)
	}
	if e := cmp.Or(pl.Effort, pl.CollaborationMode.Settings.ReasoningEffort); e != "" {
		p.effort = e
		p.firstEffort = cmp.Or(p.firstEffort, e)
	}
	if p.awaitingContext && pl.TurnID == p.turnID && pl.TurnID != "" {
		p.turnMoved = false
	}
	p.awaitingContext = false
	if pl.TurnID != "" && pl.TurnID != p.turnID {
		if err := p.flushPendingCompaction(); err != nil {
			return err
		}
		p.turnID, p.traceID, p.traceBytes, p.compactedInTurn = "", "", nil, false
		if hookrun.EvidenceLabel.MatchString(pl.TurnID) {
			p.turnID = pl.TurnID
			p.turnMoved = false
		}
	}
	return nil
}

func (p *codexHistoryParser) applySessionSource(raw json.RawMessage) error {
	spawn, isAux, auxKind := parseCodexSessionSource(raw)
	if !session.ValidID(spawn.ParentThreadID) {
		spawn.ParentThreadID = ""
	}
	if p.hasMeta && spawn.ParentThreadID != p.parentSessionID {
		return errors.New("inconsistent Codex session parent")
	}
	if spawn.ParentThreadID != "" {
		p.parentSessionID = spawn.ParentThreadID
		if p.allowParent != nil && !p.allowParent(p.parentSessionID) {
			p.identity = contexttelemetry.AgentIdentity{AgentID: p.sessionID, IsSubagent: true}
			return nil
		}
		p.identity = contexttelemetry.AgentIdentity{
			AgentID:       p.sessionID,
			ParentAgentID: spawn.ParentThreadID,
			AgentName:     cmp.Or(spawn.AgentNickname, spawn.AgentPath),
			AgentPath:     spawn.AgentPath,
			IsSubagent:    true,
		}
		return nil
	}
	if isAux || contexttelemetry.IsAuxiliaryPurpose(auxKind) {
		p.isAuxiliary = true
	}
	return nil
}

func (p *codexHistoryParser) updateContextWindow(windowSize, compactionThreshold int64) {
	if windowSize > 0 {
		p.contextWindow = windowSize
	}
	if compactionThreshold > 0 {
		p.compactionThreshold = compactionThreshold
	}
}

type codexPendingCompaction struct {
	itemID        string
	trigger       string
	preTokens     int64
	postTokens    int64
	durationMs    int64
	contextWindow int64
	threshold     int64
	turnID        string
	model         string
	traceBytes    []byte
	ts            time.Time
}

func (p *codexHistoryParser) addNative(lr *logspb.LogRecord) {
	if !p.scanOnly {
		p.segNative = append(p.segNative, lr)
	}
	p.segCount++
}

func (p *codexHistoryParser) addSupplement(lr *logspb.LogRecord) {
	if !p.scanOnly {
		p.segSupplements = append(p.segSupplements, lr)
	}
	p.segCount++
}

func (p *codexHistoryParser) emitScanRecord(ts time.Time) error {
	p.ensureSegment(ts)
	p.segCount++
	return p.maybeFlushSegmentChunk()
}

func (p *codexHistoryParser) handleCompacted(raw json.RawMessage, ts time.Time) error {
	if p.scanOnly {
		p.recordCompaction("", "", 0, 0, 0, 0, ts)
		return nil
	}
	var pl struct {
		Message            string `json:"message"`
		Trigger            string `json:"trigger"`
		Reason             string `json:"reason"`
		Auto               *bool  `json:"auto"`
		PreTokens          int64  `json:"pre_tokens"`
		TokensBefore       int64  `json:"tokens_before"`
		PostTokens         int64  `json:"post_tokens"`
		TokensAfter        int64  `json:"tokens_after"`
		ModelContextWindow int64  `json:"model_context_window"`
		AutoCompactLimit   int64  `json:"model_auto_compact_token_limit"`
	}
	_ = p.decodePayload(raw, &pl)
	p.updateContextWindow(pl.ModelContextWindow, pl.AutoCompactLimit)
	summaryBytes := int64(len(pl.Message))
	trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(pl.Trigger, pl.Reason), pl.Auto)
	pre := cmp.Or(pl.PreTokens, pl.TokensBefore)
	post := cmp.Or(pl.PostTokens, pl.TokensAfter)
	p.recordCompaction("", trigger, pre, post, 0, summaryBytes, ts)
	return nil
}

func (p *codexHistoryParser) recordCompaction(itemID, trigger string, preTokens, postTokens, durationMs, summaryBytes int64, ts time.Time) {
	if p.pendingCompaction != nil {
		c := p.pendingCompaction
		if itemID != "" && c.itemID == "" {
			c.itemID = itemID
		}
		c.trigger = cmp.Or(c.trigger, trigger)
		c.preTokens = cmp.Or(c.preTokens, preTokens)
		c.postTokens = cmp.Or(c.postTokens, postTokens)
		c.durationMs = cmp.Or(c.durationMs, durationMs)
		if p.contextWindow > 0 {
			c.contextWindow = p.contextWindow
		}
		if p.compactionThreshold > 0 {
			c.threshold = p.compactionThreshold
		}
		if c.ts.IsZero() {
			c.ts = ts
		}
		if summaryBytes > 0 && !p.scanOnly {
			p.bytes.AddSummary("", summaryBytes)
		}
		return
	}
	if p.compactedInTurn {
		if summaryBytes > 0 && !p.scanOnly {
			p.bytes.AddSummary("", summaryBytes)
		}
		return
	}
	if !p.scanOnly {
		p.bytes.Compact("", summaryBytes)
	}
	p.compactedInTurn = true
	p.pendingCompaction = &codexPendingCompaction{
		itemID:        itemID,
		trigger:       trigger,
		preTokens:     preTokens,
		postTokens:    postTokens,
		durationMs:    durationMs,
		contextWindow: p.contextWindow,
		threshold:     p.compactionThreshold,
		turnID:        p.turnID,
		model:         p.model,
		traceBytes:    p.traceBytes,
		ts:            ts,
	}
}

func (p *codexHistoryParser) flushPendingCompaction() error {
	c := p.pendingCompaction
	if c == nil {
		return nil
	}
	p.pendingCompaction = nil
	if p.scanOnly {
		return p.emitScanRecord(c.ts)
	}
	p.ensureSegment(c.ts)
	nanos := uint64(0)
	if !c.ts.IsZero() && c.ts.UnixNano() > 0 {
		nanos = uint64(c.ts.UnixNano())
	}
	lr := contexttelemetry.BuildCompactionLog(contexttelemetry.CompactionEvent{
		TimeNano:            nanos,
		SessionID:           p.sessionID,
		MainAgent:           codexTool,
		EvidenceSource:      sourceCodexRollout,
		ItemID:              c.itemID,
		Trigger:             c.trigger,
		PreTokens:           c.preTokens,
		PostTokens:          c.postTokens,
		ContextWindow:       c.contextWindow,
		CompactionThreshold: c.threshold,
		TurnID:              c.turnID,
		Model:               c.model,
		DurationMS:          c.durationMs,
		Identity:            p.identity,
		Historical:          true,
	})
	lr.TraceId = c.traceBytes
	p.addSupplement(lr)
	return p.maybeFlushSegmentChunk()
}

func (p *codexHistoryParser) emitPromptSkills(text string, ts time.Time) error {
	skills := contexttelemetry.ExtractPromptSkills(text)
	if len(skills) == 0 {
		return nil
	}
	p.ensureSegment(ts)
	if p.scanOnly {
		p.segCount += len(skills)
		return p.maybeFlushSegmentChunk()
	}
	nanos := uint64(0)
	if !ts.IsZero() && ts.UnixNano() > 0 {
		nanos = uint64(ts.UnixNano())
	}
	for _, skill := range skills {
		lr := contexttelemetry.BuildSkillLoadedLog(contexttelemetry.SkillLoadedEvent{
			TimeNano:       nanos,
			SessionID:      p.sessionID,
			MainAgent:      codexTool,
			EvidenceSource: sourceCodexRollout,
			SkillName:      skill,
			SkillSource:    semconv.TermaSkillSourcePrompt,
			TurnID:         p.turnID,
			Identity:       p.identity,
			Historical:     true,
		})
		lr.TraceId = p.traceBytes
		p.addSupplement(lr)
	}
	return p.maybeFlushSegmentChunk()
}

func (p *codexHistoryParser) emitToolSkill(callID, toolName, arguments string, trace []byte, ts time.Time) (string, error) {
	skill, ok := contexttelemetry.ExtractToolSkill(toolName, arguments)
	if !ok {
		return "", nil
	}
	p.ensureSegment(ts)
	nanos := uint64(0)
	if !ts.IsZero() && ts.UnixNano() > 0 {
		nanos = uint64(ts.UnixNano())
	}
	lr := contexttelemetry.BuildSkillLoadedLog(contexttelemetry.SkillLoadedEvent{
		TimeNano:       nanos,
		SessionID:      p.sessionID,
		MainAgent:      codexTool,
		EvidenceSource: sourceCodexRollout,
		SkillName:      skill,
		SkillSource:    semconv.TermaSkillSourceTool,
		TurnID:         p.turnID,
		ToolCallID:     callID,
		ToolName:       toolName,
		Identity:       p.identity,
		Historical:     true,
	})
	lr.TraceId = trace
	p.addSupplement(lr)
	return skill, nil
}

func cutUTF8(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

func parseCodexTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func cStrKV(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func cIntKV(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func cBoolKV(k string, v bool) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v}}}
}
