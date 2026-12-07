package omp

import (
	"cmp"
	"context"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type ompContextHookInput struct {
	SessionID           string `json:"session_id"`
	ParentSessionID     string `json:"parent_session_id"`
	Cwd                 string `json:"cwd"`
	Model               string `json:"model"`
	ContextWindow       int64  `json:"context_window"`
	CompactionThreshold int64  `json:"compaction_threshold"`
}

type ompCompactionHookInput struct {
	SessionID           string `json:"session_id"`
	ParentSessionID     string `json:"parent_session_id"`
	Cwd                 string `json:"cwd"`
	Model               string `json:"model"`
	Trigger             string `json:"trigger"`
	Auto                *bool  `json:"auto"`
	PreTokens           int64  `json:"pre_tokens"`
	PostTokens          int64  `json:"post_tokens"`
	ContextWindow       int64  `json:"context_window"`
	CompactionThreshold int64  `json:"compaction_threshold"`
	DurationMS          int64  `json:"duration_ms"`
}

type ompSkillHookInput struct {
	SessionID       string   `json:"session_id"`
	ParentSessionID string   `json:"parent_session_id"`
	Cwd             string   `json:"cwd"`
	SkillName       string   `json:"skill_name"`
	Skills          []string `json:"skills"`
	SkillSource     string   `json:"skill_source"`
	ToolName        string   `json:"tool_name"`
	ToolCallID      string   `json:"tool_call_id"`
}

var ompContextObservationDir = hookrun.AgentStateDir(name, "context-observations")

func ompHookIdentity(sessionID, parentSessionID string) contexttelemetry.AgentIdentity {
	if parentSessionID == "" || parentSessionID == sessionID {
		return contexttelemetry.AgentIdentity{}
	}
	return contexttelemetry.AgentIdentity{
		AgentID:       sessionID,
		ParentAgentID: parentSessionID,
		IsSubagent:    true,
	}
}

func contextObservation(ctx context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[ompContextHookInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if in.ContextWindow <= 0 && in.CompactionThreshold <= 0 {
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	attrs := map[string]any{
		semconv.GenAIMainAgentNameKey:  name,
		semconv.TermaEvidenceSourceKey: sourceOmpSession,
		semconv.TermaHookEventKey:      "omp-context",
	}
	if in.Model != "" {
		attrs[semconv.GenAIRequestModelKey] = in.Model
	}
	if in.ParentSessionID != "" && in.ParentSessionID != in.SessionID {
		attrs[semconv.TermaSessionParentIDKey] = in.ParentSessionID
	}
	contexttelemetry.ApplyContextWindowMap(attrs, in.ContextWindow, in.CompactionThreshold)
	ompHookIdentity(in.SessionID, in.ParentSessionID).ApplyMap(attrs)
	env.CaptureObservation(ctx, r, hookrun.Observation{
		Tool:      name,
		Source:    sourceOmpSession,
		StateDir:  ompContextObservationDir,
		SessionID: in.SessionID,
		Hook:      "omp-context",
		Attrs:     attrs,
	})
	return nil
}

func compaction(ctx context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[ompCompactionHookInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	attrs := contexttelemetry.BuildCompactionAttrs(contexttelemetry.CompactionEvent{
		TimeNano:            uint64(max(0, env.Time().UnixNano())),
		MainAgent:           name,
		EvidenceSource:      sourceOmpSession,
		HookEvent:           "session_compact",
		Trigger:             contexttelemetry.NormalizeCompactionTrigger(in.Trigger, in.Auto),
		PreTokens:           in.PreTokens,
		PostTokens:          in.PostTokens,
		ContextWindow:       in.ContextWindow,
		CompactionThreshold: in.CompactionThreshold,
		Model:               in.Model,
		DurationMS:          in.DurationMS,
		Identity:            ompHookIdentity(in.SessionID, in.ParentSessionID),
	})
	if in.ParentSessionID != "" && in.ParentSessionID != in.SessionID {
		attrs[semconv.TermaSessionParentIDKey] = in.ParentSessionID
	}
	env.EmitFor(r, spool.Event{Name: semconv.TermaCompactionEvent, SessionID: in.SessionID, Attrs: attrs})
	return nil
}

func skillLoaded(ctx context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[ompSkillHookInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	seen := map[string]bool{}
	var skills []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s != "" && !seen[s] {
			seen[s] = true
			skills = append(skills, s)
		}
	}
	add(in.SkillName)
	for _, s := range in.Skills {
		add(s)
	}
	if len(skills) == 0 {
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	src := cmp.Or(strings.TrimSpace(in.SkillSource), semconv.TermaSkillSourceTool)
	id := ompHookIdentity(in.SessionID, in.ParentSessionID)
	for _, skillName := range skills {
		attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
			MainAgent:      name,
			EvidenceSource: sourceOmpSession,
			HookEvent:      "omp-skill",
			SkillName:      skillName,
			SkillSource:    src,
			ToolCallID:     in.ToolCallID,
			ToolName:       in.ToolName,
			Identity:       id,
		})
		if in.ParentSessionID != "" && in.ParentSessionID != in.SessionID {
			attrs[semconv.TermaSessionParentIDKey] = in.ParentSessionID
		}
		env.EmitFor(r, spool.Event{Name: semconv.TermaSkillLoadedEvent, SessionID: in.SessionID, Attrs: attrs})
	}
	return nil
}
