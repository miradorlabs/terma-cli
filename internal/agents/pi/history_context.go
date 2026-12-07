package pi

import (
	"encoding/json"
	"math"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func positiveIntPtr(v *float64) int64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v <= 0 {
		return 0
	}
	return int64(math.Round(*v))
}

func firstPositive(vals ...*float64) int64 {
	for _, v := range vals {
		if n := positiveIntPtr(v); n > 0 {
			return n
		}
	}
	return 0
}

func (p *parser) updateNodeContext(n *piNode, e *piEntry) {
	if w := firstPositive(e.ContextWindow, e.TokensLimit); w > 0 {
		n.contextWindow = w
	}
	if th := positiveIntPtr(e.CompactionThreshold); th > 0 {
		n.compactionThreshold = th
	}
	if e.Message != nil {
		if w := firstPositive(e.Message.ContextWindow, e.Message.TokensLimit); w > 0 {
			n.contextWindow = w
		}
		if th := positiveIntPtr(e.Message.CompactionThreshold); th > 0 {
			n.compactionThreshold = th
		}
	}
	switch e.Type {
	case "message":
		if e.Message == nil {
			return
		}
		switch e.Message.Role {
		case "system":
			if b := int64(len(textOf(e.Message.Content))); b > 0 {
				n.bytes.SystemBytes = b
			}
		case "user":
			n.bytes.MessagesBytes += int64(len(textOf(e.Message.Content)))
		case "assistant":
			n.bytes.MessagesBytes += int64(len(textOf(e.Message.Content)))
			for _, part := range parts(e.Message.Content) {
				if part.Type == "toolCall" {
					n.bytes.ToolsBytes += int64(len(part.Name) + len(part.Arguments))
				}
			}
		case "toolResult":
			resBytes := int64(len(textOf(e.Message.Content)))
			if contexttelemetry.IsFileReadTool(e.Message.ToolName) {
				n.bytes.FilesBytes += resBytes
			} else {
				n.bytes.ToolsBytes += resBytes
			}
		}
	case "custom_message":
		n.bytes.MessagesBytes += int64(len(textOf(e.Content)))
	case "compaction":
		sys := n.bytes.SystemBytes
		n.bytes = contexttelemetry.CategoryBytes{
			SystemBytes:  sys,
			SummaryBytes: int64(len(e.Summary)),
		}
	}
}

func (p *parser) emitPromptSkills(text, turnID string, ms float64, extra ...string) {
	p.emitSkills(text, turnID, ms, semconv.TermaSkillSourcePrompt, extra...)
}

func (p *parser) emitCustomMessageSkills(text, turnID string, ms float64, extra ...string) {
	p.emitSkills(text, turnID, ms, "", extra...)
}

func (p *parser) emitSkills(text, turnID string, ms float64, source string, extra ...string) {
	if !p.supplements {
		return
	}
	skills := contexttelemetry.ExtractPromptSkills(text)
	for _, s := range extra {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(skills, s) {
			skills = append(skills, s)
		}
	}
	t := msNanos(ms)
	trigger := ""
	if source == semconv.TermaSkillSourcePrompt {
		trigger = semconv.TermaSkillTriggerUser
	}
	for _, skill := range skills {
		p.supp = append(p.supp, contexttelemetry.BuildSkillLoadedLog(contexttelemetry.SkillLoadedEvent{
			TimeNano:       t,
			SessionID:      p.sessionID,
			MainAgent:      name,
			EvidenceSource: "pi_history",
			SkillName:      skill,
			SkillSource:    source,
			SkillTrigger:   trigger,
			TurnID:         turnID,
			Historical:     true,
		}))
	}
}

func customSkillName(e *piEntry) string {
	if !strings.EqualFold(strings.TrimSpace(e.CustomType), "skill") {
		return ""
	}
	var details struct {
		Name  string `json:"name"`
		Skill string `json:"skill"`
	}
	if len(e.Details) > 0 && json.Unmarshal(e.Details, &details) == nil {
		if details.Name != "" {
			return details.Name
		}
		if details.Skill != "" {
			return details.Skill
		}
	}
	return e.Name
}

func extractPiToolSkill(toolName, rawPath, args, resolvedFile string) string {
	if skill, ok := contexttelemetry.ExtractToolSkill(toolName, args); ok {
		return skill
	}
	if contexttelemetry.IsFileReadTool(toolName) {
		if skill := contexttelemetry.ExtractSkillFromPath(resolvedFile); skill != "" {
			return skill
		}
		if skill := contexttelemetry.ExtractSkillFromPath(rawPath); skill != "" {
			return skill
		}
	}
	return ""
}

func (p *parser) emitToolSkill(skill, toolName, callID, turnID string, ms float64) {
	if !p.supplements || skill == "" {
		return
	}
	p.supp = append(p.supp, contexttelemetry.BuildSkillLoadedLog(contexttelemetry.SkillLoadedEvent{
		TimeNano:       msNanos(ms),
		SessionID:      p.sessionID,
		MainAgent:      name,
		EvidenceSource: "pi_history",
		SkillName:      skill,
		SkillSource:    semconv.TermaSkillSourceTool,
		TurnID:         turnID,
		ToolCallID:     callID,
		ToolName:       toolName,
		Historical:     true,
	}))
}

func (p *parser) emitCompactionEvent(e *piEntry, n *piNode, model, trigger string, preTokens, postTokens int64, ms float64) {
	if !p.supplements {
		return
	}
	p.supp = append(p.supp, contexttelemetry.BuildCompactionLog(contexttelemetry.CompactionEvent{
		TimeNano:            msNanos(ms),
		SessionID:           p.sessionID,
		MainAgent:           name,
		EvidenceSource:      "pi_history",
		ItemID:              e.ID,
		Trigger:             trigger,
		PreTokens:           preTokens,
		PostTokens:          postTokens,
		ContextWindow:       n.contextWindow,
		CompactionThreshold: n.compactionThreshold,
		Model:               model,
		Historical:          true,
	}))
}
