package muse

import (
	"cmp"
	"encoding/json"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func firstPositiveCount(raws ...json.RawMessage) int64 {
	for _, raw := range raws {
		if n, there, ok := count(raw); there && ok && n > 0 {
			return n
		}
	}
	return 0
}

func (p *parser) agentIdentity(name string) contexttelemetry.AgentIdentity {
	if name == "" {
		return contexttelemetry.AgentIdentity{}
	}
	agentName := ""
	if ch := p.c.Children[name]; ch != nil {
		agentName = ch.Agent
	}
	return contexttelemetry.AgentIdentity{
		AgentID:       name,
		ParentAgentID: p.root,
		AgentName:     agentName,
		IsSubagent:    true,
	}
}

func (p *parser) updateStreamLimits(name string, win, thresh int64) {
	s := p.c.stream(name)
	if win > 0 {
		s.ContextWindow = win
	}
	if thresh > 0 {
		s.CompactionThreshold = thresh
	}
}

func (p *parser) applyContext(name string, attrs map[string]any, includeBytes bool) {
	p.agentIdentity(name).ApplyMap(attrs)
	attrs[semconv.TermaCallCategoryKey] = semconv.TermaCallCategoryConversation
	s := p.c.stream(name)
	contexttelemetry.ApplyContextWindowMap(attrs, s.ContextWindow, s.CompactionThreshold)
	if includeBytes {
		s.Bytes.ApplyMap(attrs)
	}
}

func (p *parser) emitPromptSkills(name string, e envelope, run, text string) bool {
	skills := contexttelemetry.ExtractPromptSkills(text)
	if len(skills) == 0 {
		return true
	}
	turn := ""
	if name == "" {
		turn = run
	}
	id := p.agentIdentity(name)
	sid := p.sessionOf(name)
	for _, skill := range skills {
		attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
			MainAgent:      museTool,
			EvidenceSource: evidenceSource,
			SkillName:      skill,
			SkillSource:    semconv.TermaSkillSourcePrompt,
			TurnID:         turn,
			Identity:       id,
		})
		if !p.send(newEvent(semconv.TermaSkillLoadedEvent, sid, e, attrs)) {
			return false
		}
	}
	return true
}

func (p *parser) emitToolSkill(name string, at time.Time, skill, toolName, callID, run string) bool {
	if skill == "" {
		return true
	}
	turn := ""
	if name == "" {
		turn = run
	}
	attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
		MainAgent:      museTool,
		EvidenceSource: evidenceSource,
		SkillName:      skill,
		SkillSource:    semconv.TermaSkillSourceTool,
		TurnID:         turn,
		ToolCallID:     callID,
		ToolName:       toolName,
		Identity:       p.agentIdentity(name),
	})
	return p.send(spool.Event{Name: semconv.TermaSkillLoadedEvent, SessionID: p.sessionOf(name), Time: at, Attrs: attrs})
}

func (p *parser) emitCompaction(name string, e envelope, run, itemID, trigger string, preTokens, postTokens int64, summary string) bool {
	s := p.c.stream(name)
	sys := s.Bytes.SystemBytes
	s.Bytes = contexttelemetry.CategoryBytes{
		SystemBytes:  sys,
		SummaryBytes: int64(len(summary)),
	}
	turn := ""
	if name == "" {
		turn = run
	}
	attrs := contexttelemetry.BuildCompactionAttrs(contexttelemetry.CompactionEvent{
		TimeNano:            uint64(max(0, e.at().UnixNano())),
		MainAgent:           museTool,
		EvidenceSource:      evidenceSource,
		ItemID:              itemID,
		Trigger:             trigger,
		PreTokens:           preTokens,
		PostTokens:          postTokens,
		ContextWindow:       s.ContextWindow,
		CompactionThreshold: s.CompactionThreshold,
		TurnID:              turn,
		Model:               p.model(name),
		Identity:            p.agentIdentity(name),
	})
	return p.send(newEvent(semconv.TermaCompactionEvent, p.sessionOf(name), e, attrs))
}

func (p *parser) compactionEvent(name string, e envelope, run string, ev runEvent) bool {
	win := firstPositiveCount(ev.ContextWindow, ev.ContextWindowTokens)
	thresh := firstPositiveCount(ev.CompactionThreshold, ev.CompactionThresholdTokens)
	p.updateStreamLimits(name, win, thresh)
	trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(ev.Trigger, ev.Reason), ev.Auto)
	preTokens := firstPositiveCount(ev.PreTokens, ev.TokensBefore)
	postTokens := firstPositiveCount(ev.PostTokens, ev.TokensAfter)
	return p.emitCompaction(name, e, run, cmp.Or(ev.MessageID, e.ID), trigger, preTokens, postTokens, cmp.Or(ev.Summary, ev.Text))
}
