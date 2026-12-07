package copilot

import (
	"cmp"
	"encoding/json"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type cpCompaction struct {
	inter               *cpInteraction
	scope               string
	itemID              string
	trigger             string
	preTokens           int64
	postTokens          int64
	contextWindow       int64
	compactionThreshold int64
	durationMs          int64
	model               string
	at                  time.Time
}

type cpSkillLoad struct {
	inter      *cpInteraction
	scope      string
	skillName  string
	source     string
	toolCallID string
	toolName   string
	at         time.Time
}

func (r *cpReplay) updateContextWindow(windowSize, threshold int64) {
	if windowSize > 0 {
		r.contextWindow = windowSize
	}
	if threshold > 0 {
		r.compactionThreshold = threshold
	}
}

func (r *cpReplay) compactionStart(ev cpEnvelope) {
	var d struct {
		AgentID          string `json:"agentId"`
		ParentToolCallID string `json:"parentToolCallId"`
		ContextWindow    int64  `json:"contextWindow"`
		MaxContextTokens int64  `json:"maxContextTokens"`
		Threshold        int64  `json:"compactionThreshold"`
	}
	_ = decodeCp(ev.Data, &d)
	r.updateContextWindow(cmp.Or(d.ContextWindow, d.MaxContextTokens), d.Threshold)
	scope := r.scopeOf(ev, d.AgentID, d.ParentToolCallID)
	if r.compactionStarts == nil {
		r.compactionStarts = map[string]time.Time{}
	}
	r.compactionStarts[scope] = r.now
}

func (r *cpReplay) compactionComplete(ev cpEnvelope) {
	var d struct {
		AgentID             string  `json:"agentId"`
		ParentToolCallID    string  `json:"parentToolCallId"`
		Trigger             string  `json:"trigger"`
		Reason              string  `json:"reason"`
		Auto                *bool   `json:"auto"`
		PreTokens           int64   `json:"preTokens"`
		PreTokensSnake      int64   `json:"pre_tokens"`
		TokensBefore        int64   `json:"tokensBefore"`
		PostTokens          int64   `json:"postTokens"`
		PostTokensSnake     int64   `json:"post_tokens"`
		TokensAfter         int64   `json:"tokensAfter"`
		ContextWindow       int64   `json:"contextWindow"`
		MaxContextTokens    int64   `json:"maxContextTokens"`
		CompactionThreshold int64   `json:"compactionThreshold"`
		Summary             string  `json:"summary"`
		SummaryContent      string  `json:"summaryContent"`
		DurationMs          float64 `json:"durationMs"`
		Model               string  `json:"model"`
	}
	_ = decodeCp(ev.Data, &d)
	r.updateContextWindow(cmp.Or(d.ContextWindow, d.MaxContextTokens), d.CompactionThreshold)
	scope := r.scopeOf(ev, d.AgentID, d.ParentToolCallID)
	summary := cmp.Or(d.Summary, d.SummaryContent)
	r.bytes.Compact(scope, int64(len(summary)))
	in := r.openInteraction()
	if scope != "" {
		in = r.rootOfScope(scope)
	}
	durMs := int64(d.DurationMs)
	if durMs <= 0 && !r.now.IsZero() {
		if start, ok := r.compactionStarts[scope]; ok && !start.IsZero() && !r.now.Before(start) {
			durMs = r.now.Sub(start).Milliseconds()
		}
	}
	delete(r.compactionStarts, scope)
	trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(d.Trigger, d.Reason), d.Auto)
	if trigger == "" && ev.Type == "session.truncation" {
		trigger = semconv.TermaCompactionTriggerAuto
	}
	r.compactions = append(r.compactions, cpCompaction{
		inter:               in,
		scope:               scope,
		itemID:              ev.ID,
		trigger:             trigger,
		preTokens:           cmp.Or(d.PreTokens, d.PreTokensSnake, d.TokensBefore),
		postTokens:          cmp.Or(d.PostTokens, d.PostTokensSnake, d.TokensAfter),
		contextWindow:       r.contextWindow,
		compactionThreshold: r.compactionThreshold,
		durationMs:          durMs,
		model:               cmp.Or(d.Model, r.model),
		at:                  r.now,
	})
}

func (r *cpReplay) skillInvoked(ev cpEnvelope) {
	var d struct {
		Name             string `json:"name"`
		SkillName        string `json:"skillName"`
		Skill            string `json:"skill"`
		ToolCallID       string `json:"toolCallId"`
		AgentID          string `json:"agentId"`
		ParentToolCallID string `json:"parentToolCallId"`
	}
	if !decodeCp(ev.Data, &d) {
		return
	}
	skillName := cmp.Or(d.Name, d.SkillName, d.Skill)
	if skillName == "" {
		return
	}
	scope := r.scopeOf(ev, d.AgentID, d.ParentToolCallID)
	in := r.openInteraction()
	if scope != "" {
		in = r.rootOfScope(scope)
	}
	r.recordToolSkillLoad(in, scope, skillName, d.ToolCallID, "skill")
}

func (r *cpReplay) recordToolSkillLoad(in *cpInteraction, scope, skillName, toolCallID, toolName string) {
	if skillName == "" {
		return
	}
	if toolCallID != "" {
		if r.skillToolCalls == nil {
			r.skillToolCalls = map[string]bool{}
		}
		if r.skillToolCalls[toolCallID] {
			return
		}
		r.skillToolCalls[toolCallID] = true
	}
	r.skillLoads = append(r.skillLoads, cpSkillLoad{
		inter:      in,
		scope:      scope,
		skillName:  skillName,
		source:     semconv.TermaSkillSourceTool,
		toolCallID: toolCallID,
		toolName:   toolName,
		at:         r.now,
	})
}

func (r *cpReplay) recordPromptSkills(in *cpInteraction, scope, text string) {
	for _, skill := range contexttelemetry.ExtractPromptSkills(text) {
		r.skillLoads = append(r.skillLoads, cpSkillLoad{
			inter:     in,
			scope:     scope,
			skillName: skill,
			source:    semconv.TermaSkillSourcePrompt,
			at:        r.now,
		})
	}
}

func (r *cpReplay) recordUserMessageContext(in *cpInteraction, scope string, d cpUserMessage) {
	if d.Content == "" {
		return
	}
	if d.AgentAuthored || d.IsAutopilotContinuation || !isHumanSource(d.Source) {
		r.bytes.AddSystem(scope, int64(len(d.Content)))
	} else {
		r.bytes.AddMessages(scope, int64(len(d.Content)))
	}
	r.recordPromptSkills(in, scope, d.Content)
}

func (r *cpReplay) scopeIdentity(scope string) contexttelemetry.AgentIdentity {
	if scope == "" {
		return contexttelemetry.AgentIdentity{}
	}
	id := contexttelemetry.AgentIdentity{
		AgentID:    scope,
		IsSubagent: true,
	}
	if s := r.subs[scope]; s != nil {
		id.AgentName = cmp.Or(s.agentName, s.agentType)
		if s.launch != nil && s.launch.scope != "" {
			id.ParentAgentID = s.launch.scope
		}
	}
	return id
}

func (r *cpReplay) compactionLogsFor(in *cpInteraction) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, c := range r.compactions {
		if c.inter != in {
			continue
		}
		out = append(out, contexttelemetry.BuildCompactionLog(contexttelemetry.CompactionEvent{
			TimeNano:            nanos(c.at),
			SessionID:           r.sessionID,
			MainAgent:           name,
			EvidenceSource:      "copilot_events",
			ItemID:              c.itemID,
			Trigger:             c.trigger,
			PreTokens:           c.preTokens,
			PostTokens:          c.postTokens,
			ContextWindow:       c.contextWindow,
			CompactionThreshold: c.compactionThreshold,
			TurnID:              in.id,
			Model:               c.model,
			DurationMS:          c.durationMs,
			Identity:            r.scopeIdentity(c.scope),
			Historical:          true,
		}))
	}
	for _, sk := range r.skillLoads {
		if sk.inter != in {
			continue
		}
		out = append(out, contexttelemetry.BuildSkillLoadedLog(contexttelemetry.SkillLoadedEvent{
			TimeNano:       nanos(sk.at),
			SessionID:      r.sessionID,
			MainAgent:      name,
			EvidenceSource: "copilot_events",
			SkillName:      sk.skillName,
			SkillSource:    sk.source,
			TurnID:         in.id,
			ToolCallID:     sk.toolCallID,
			ToolName:       sk.toolName,
			Identity:       r.scopeIdentity(sk.scope),
			Historical:     true,
		}))
	}
	return out
}

func isCopilotAuxiliaryCall(c *cpCall) bool {
	if c == nil || c.usage == nil {
		return false
	}
	return contexttelemetry.IsAuxiliaryPurpose(c.usage.InteractionType) || contexttelemetry.IsAuxiliaryPurpose(c.usage.Initiator)
}

func decodeJSONObjectBytes(raw json.RawMessage) int64 {
	return int64(len(raw))
}
