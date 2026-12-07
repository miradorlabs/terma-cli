package omp

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (p *ompHistoryParser) agentKey() string {
	if p.subagent {
		return cmp.Or(p.agentID, p.curSessionID)
	}
	return ""
}

func (p *ompHistoryParser) agentIdentity() contexttelemetry.AgentIdentity {
	if !p.subagent {
		return contexttelemetry.AgentIdentity{}
	}
	return contexttelemetry.AgentIdentity{
		AgentID:       cmp.Or(p.agentID, p.curSessionID),
		ParentAgentID: p.parentSessionID,
		AgentName:     p.agentName,
		IsSubagent:    true,
	}
}

func (p *ompHistoryParser) updateContextWindow(windowSize, threshold int64) {
	if windowSize > 0 {
		p.contextWindow = windowSize
	}
	if threshold > 0 {
		p.compactionThreshold = threshold
	}
}

func (p *ompHistoryParser) handleCompaction(rec *ompLine, ts time.Time) error {
	p.updateContextWindow(rec.ContextWindow, rec.CompactionThreshold)
	p.bytes.Compact(p.agentKey(), int64(len(rec.Summary)))
	if rec.Type != "compaction" || p.isCopiedPrefix(ts) || !p.includeSupplemental {
		return nil
	}
	trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(rec.Trigger, rec.Reason, rec.Method), rec.Auto)
	if trigger == "" && rec.FromExtension != nil && !*rec.FromExtension {
		trigger = semconv.TermaCompactionTriggerAuto
	}
	durMs := int64(0)
	if rec.Duration != nil && *rec.Duration > 0 {
		durMs = int64(*rec.Duration)
	}
	p.segSupp = append(p.segSupp, contexttelemetry.BuildCompactionLog(contexttelemetry.CompactionEvent{
		TimeNano:            timeNanos(ts),
		SessionID:           p.curSessionID,
		MainAgent:           name,
		EvidenceSource:      sourceOmpSession,
		ItemID:              rec.ID,
		Trigger:             trigger,
		PreTokens:           cmp.Or(rec.TokensBefore, rec.PreTokens),
		PostTokens:          cmp.Or(rec.TokensAfter, rec.PostTokens),
		ContextWindow:       p.contextWindow,
		CompactionThreshold: p.compactionThreshold,
		Model:               cmp.Or(rec.Model, p.configuredModel),
		DurationMS:          durMs,
		Identity:            p.agentIdentity(),
		Historical:          true,
	}))
	return p.maybeFlushSegment()
}

func (p *ompHistoryParser) handleCustomMessage(rec *ompLine, ts time.Time) error {
	text := ompRawText(rec.Content)
	if text == "" {
		return nil
	}
	p.bytes.AddMessages(p.agentKey(), int64(len(text)))
	if p.isCopiedPrefix(ts) || !p.includeSupplemental {
		return nil
	}
	for _, skill := range contexttelemetry.ExtractPromptSkills(text) {
		p.emitSkillLog(skill, "", "", "", ts)
	}
	if strings.Contains(strings.ToLower(rec.CustomType), "skill") {
		if skill := contexttelemetry.ExtractSkillFromPath(rec.CustomType); skill != "" {
			p.emitSkillLog(skill, "", "", "", ts)
		}
	}
	return p.maybeFlushSegment()
}

func (p *ompHistoryParser) emitPromptSkills(text string, ts time.Time) {
	if !p.includeSupplemental || text == "" {
		return
	}
	for _, skill := range contexttelemetry.ExtractPromptSkills(text) {
		p.emitSkillLog(skill, semconv.TermaSkillSourcePrompt, "", "", ts)
	}
}

func (p *ompHistoryParser) emitSkillLog(skill, source, toolName, callID string, ts time.Time) {
	if !p.includeSupplemental || skill == "" {
		return
	}
	p.segSupp = append(p.segSupp, contexttelemetry.BuildSkillLoadedLog(contexttelemetry.SkillLoadedEvent{
		TimeNano:       timeNanos(ts),
		SessionID:      p.curSessionID,
		MainAgent:      name,
		EvidenceSource: sourceOmpSession,
		SkillName:      skill,
		SkillSource:    source,
		ToolCallID:     callID,
		ToolName:       toolName,
		Identity:       p.agentIdentity(),
		Historical:     true,
	}))
}

func ompDetectToolSkill(toolName string, argsRaw json.RawMessage) string {
	if skill, ok := contexttelemetry.ExtractToolSkill(toolName, argsRaw); ok {
		return skill
	}
	if !contexttelemetry.IsFileReadTool(toolName) {
		return ""
	}
	var args struct {
		Path string `json:"path"`
		URI  string `json:"uri"`
	}
	if json.Unmarshal(argsRaw, &args) == nil {
		for _, candidate := range []string{args.Path, args.URI} {
			if skill := contexttelemetry.ExtractSkillFromPath(candidate); skill != "" {
				return skill
			}
		}
	}
	return ""
}

func ompRawText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	var b strings.Builder
	for _, blk := range parseOmpContentBlocks(trimmed) {
		if blk.Text != "" {
			b.WriteString(blk.Text)
		}
	}
	return b.String()
}

func ompAssistantBytes(blocks []ompContentBlock) (msgBytes, toolBytes int64) {
	for _, blk := range blocks {
		switch blk.Type {
		case "text":
			msgBytes += int64(len(blk.Text))
		case "thinking":
			msgBytes += int64(len(blk.Thinking))
		case "toolCall":
			toolBytes += int64(len(blk.Name) + len(blk.Arguments))
		}
	}
	return msgBytes, toolBytes
}
