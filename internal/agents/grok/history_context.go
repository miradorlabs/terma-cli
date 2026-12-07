package grok

import (
	"cmp"
	"strconv"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (r *grokReplay) identity() contexttelemetry.AgentIdentity {
	if !r.summary.subagent() && r.parentID == "" {
		return contexttelemetry.AgentIdentity{}
	}
	return contexttelemetry.AgentIdentity{
		AgentID:       r.id,
		ParentAgentID: cmp.Or(r.parentID, r.summary.ParentSessionID),
		AgentName:     r.subagentType(),
		IsSubagent:    true,
	}
}

func (r *grokReplay) updateContextWindow(windowSize, threshold int64) {
	if windowSize > 0 {
		r.contextWindow = windowSize
	}
	if threshold > 0 {
		r.compactionThreshold = threshold
	}
}

func (r *grokReplay) detectToolSkill(t *grokTool) string {
	for _, raw := range []any{t.xaiInput, t.input} {
		if raw == nil {
			continue
		}
		if sk, ok := contexttelemetry.ExtractToolSkill(t.name, raw); ok {
			return sk
		}
	}
	if contexttelemetry.IsFileReadTool(t.name) {
		if sk := contexttelemetry.ExtractSkillFromPath(t.filePath); sk != "" {
			return sk
		}
		for _, loc := range t.locations {
			if sk := contexttelemetry.ExtractSkillFromPath(loc); sk != "" {
				return sk
			}
		}
	}
	return ""
}

func (r *grokReplay) compactionSuppRec(c grokCompaction, model, promptID string) grokRec {
	var pre, post, durMs int64
	if c.before != nil && *c.before > 0 {
		pre = *c.before
	}
	if c.after != nil && *c.after > 0 {
		post = *c.after
	}
	if c.startAt > 0 && c.at >= c.startAt {
		durMs = (c.at - c.startAt) / 1e6
	}
	attrs := contexttelemetry.BuildCompactionAttrs(contexttelemetry.CompactionEvent{
		TimeNano:            uint64(max(0, c.at)),
		MainAgent:           name,
		EvidenceSource:      "grok_updates",
		ItemID:              "compaction-" + strconv.FormatInt(c.line, 10),
		Trigger:             c.trigger,
		PreTokens:           pre,
		PostTokens:          post,
		ContextWindow:       cmp.Or(c.contextWindow, r.contextWindow),
		CompactionThreshold: cmp.Or(c.compactionThreshold, r.compactionThreshold),
		TurnID:              promptID,
		Model:               model,
		DurationMS:          durMs,
		Identity:            r.identity(),
	})
	return grokRec{event: semconv.TermaCompactionEvent, line: c.line, sub: 1, at: c.at, attrs: r.suppAttrs(attrs)}
}

func (r *grokReplay) skillSuppRec(line, sub, at int64, skill, source, toolName, toolCallID, promptID string) grokRec {
	attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
		MainAgent:      name,
		EvidenceSource: "grok_updates",
		SkillName:      skill,
		SkillSource:    source,
		TurnID:         promptID,
		ToolCallID:     toolCallID,
		ToolName:       toolName,
		Identity:       r.identity(),
	})
	return grokRec{event: semconv.TermaSkillLoadedEvent, line: line, sub: sub, at: at, attrs: r.suppAttrs(attrs)}
}

func grokAppendIdentityOTLP(attrs []*commonpb.KeyValue, id contexttelemetry.AgentIdentity) []*commonpb.KeyValue {
	return id.AppendOTLP(attrs)
}
