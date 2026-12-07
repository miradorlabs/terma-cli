package antigravity

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type antigravityStatusLineModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Effort      string `json:"effort"`
}

type antigravityStatusLineContext struct {
	ContextWindowSize   int64    `json:"context_window_size"`
	CompactionThreshold int64    `json:"compaction_threshold"`
	UsedPercentage      *float64 `json:"used_percentage"`
	TotalInputTokens    int64    `json:"total_input_tokens"`
	TotalOutputTokens   int64    `json:"total_output_tokens"`
	CurrentUsage        *struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	} `json:"current_usage"`
}

func captureAntigravityContextStatusLine(e hookrun.Env, r *hookrun.Repo, p *antigravityStatusLinePayload) bool {
	if e.Spool == nil || p.ContextWindow == nil {
		return false
	}
	cw := p.ContextWindow
	var curTokens int64
	if cw.CurrentUsage != nil {
		curTokens = cw.CurrentUsage.InputTokens + cw.CurrentUsage.CacheCreationInputTokens + cw.CurrentUsage.CacheReadInputTokens
	}
	if cw.ContextWindowSize <= 0 && cw.CompactionThreshold <= 0 && curTokens <= 0 && (cw.UsedPercentage == nil || *cw.UsedPercentage <= 0) {
		return false
	}
	id := p.id()
	now := e.Time()
	path := filepath.Join(e.StateDir, antigravityStatusLineDir, hookrun.EvidenceID(id)+".context.json")
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return false
	}
	unlock, err := hookrun.LockEvidence(path + ".lock")
	if err != nil {
		return false
	}
	defer unlock()
	var prev *antigravitySeatState
	if b, err := os.ReadFile(path); err == nil {
		var s antigravitySeatState
		if json.Unmarshal(b, &s) == nil {
			prev = &s
		}
	}
	snapPayload := map[string]any{
		"window":    cw.ContextWindowSize,
		"threshold": cw.CompactionThreshold,
		"tokens":    curTokens,
		"used_pct":  cw.UsedPercentage,
		"project":   r.RouteKey(),
		"lane":      e.Spool.Lane(),
	}
	snapshot, _ := json.Marshal(snapPayload)
	next := antigravitySeatState{EmittedAt: now, Hash: hookrun.EvidenceID(string(snapshot)), Sequence: 1}
	if prev != nil && prev.Hash == next.Hash && !now.Before(prev.EmittedAt) && now.Sub(prev.EmittedAt) < hookrun.QuotaHeartbeat {
		return false
	}
	if prev != nil {
		next.Stream, next.Sequence = prev.Stream, prev.Sequence+1
	}
	if next.Stream == "" {
		next.Stream = rand.Text()
	}
	attrs := map[string]any{
		semconv.GenAIMainAgentNameKey:       antigravityTool,
		semconv.TermaEvidenceSourceKey:      sourceAntigravityStatusline,
		semconv.TermaHookEventKey:           "statusline",
		semconv.TermaObservationStreamKey:   next.Stream,
		semconv.TermaObservationSequenceKey: next.Sequence,
		semconv.TermaObservationIDKey:       hookrun.EvidenceID(id + "\x00context\x00" + next.Stream + "\x00" + strconv.FormatUint(next.Sequence, 10) + "\x00" + next.Hash),
	}
	contexttelemetry.ApplyContextWindowMap(attrs, cw.ContextWindowSize, cw.CompactionThreshold)
	if curTokens > 0 {
		attrs[semconv.TermaContextTokensKey] = curTokens
	}
	if cw.UsedPercentage != nil && *cw.UsedPercentage >= 0 && *cw.UsedPercentage <= 100 {
		attrs[semconv.TermaContextUsedPercentKey] = *cw.UsedPercentage
	}
	if r.ProjectID != "" {
		attrs[hookrun.AttrProjectID] = r.ProjectID
	}
	if err := e.Spool.Append(e.Routed(r, spool.Event{
		Time:       now,
		Name:       semconv.TermaSessionObservationEvent,
		SessionID:  id,
		Repository: r.Repository,
		Global:     e.Policy.Global(),
		Attrs:      attrs,
	})); err != nil {
		e.Logf("antigravity context observation append: %v", err)
		return false
	}
	b, _ := json.Marshal(next)
	fresh := prev == nil
	if err := hookrun.WriteState(path, b); err == nil && fresh {
		hookrun.PruneState(filepath.Dir(path), now.Add(-hookrun.SnapshotStateRetention))
	}
	return true
}

func isAntigravityCompactionStep(typ string) bool {
	switch typ {
	case "COMPACTION", "CONTEXT_COMPACTION", "CHECKPOINT":
		return true
	default:
		return false
	}
}

func isAntigravityAuxiliaryStep(s antigravityStep) bool {
	if strings.EqualFold(s.CallCategory, semconv.TermaCallCategoryAuxiliary) {
		return true
	}
	return contexttelemetry.IsAuxiliaryPurpose(s.Purpose)
}

func antigravityCompactionEvent(id string, s antigravityStep, turn string, identity contexttelemetry.AgentIdentity, window, threshold int64) spool.Event {
	trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(s.Trigger, s.Reason), s.Auto)
	if trigger == "" && s.Type == "CHECKPOINT" {
		trigger = semconv.TermaCompactionTriggerAuto
	}
	attrs := contexttelemetry.BuildCompactionAttrs(contexttelemetry.CompactionEvent{
		MainAgent:           antigravityTool,
		EvidenceSource:      sourceAntigravityTranscript,
		ItemID:              antigravityStepID(s),
		Trigger:             trigger,
		PreTokens:           s.PreTokens,
		PostTokens:          s.PostTokens,
		ContextWindow:       cmp.Or(s.ContextWindow, window),
		CompactionThreshold: cmp.Or(s.CompactionThreshold, threshold),
		TurnID:              turn,
		Model:               s.Model,
		Identity:            identity,
	})
	attrs[semconv.TermaStepIndexKey] = *s.StepIndex
	return spool.Event{Name: semconv.TermaCompactionEvent, SessionID: id, Attrs: attrs}
}

func antigravitySkillEvent(id string, stepIdx int64, hasStep bool, turn, skill, source, toolName, callID string, identity contexttelemetry.AgentIdentity) spool.Event {
	attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
		MainAgent:      antigravityTool,
		EvidenceSource: sourceAntigravityTranscript,
		SkillName:      skill,
		SkillSource:    source,
		TurnID:         turn,
		StepIndex:      stepIdx,
		HasStepIndex:   hasStep,
		ToolCallID:     callID,
		ToolName:       toolName,
		Identity:       identity,
	})
	return spool.Event{Name: semconv.TermaSkillLoadedEvent, SessionID: id, Attrs: attrs}
}

func applyAntigravityByteUpdate(b *contexttelemetry.CategoryBytes, s antigravityStep) {
	switch s.Type {
	case "USER_INPUT":
		text := s.Content
		if p, ok := antigravityPrompt(s.Content); ok {
			text = p
		}
		if strings.EqualFold(s.Source, "SYSTEM") {
			b.SystemBytes += int64(len(text))
		} else {
			b.MessagesBytes += int64(len(text))
		}
	case "PLANNER_RESPONSE":
		if isAntigravityAuxiliaryStep(s) {
			return
		}
		b.MessagesBytes += int64(len(s.Content))
		for _, tc := range s.ToolCalls {
			b.ToolsBytes += int64(len(tc.Name) + len(tc.Args))
		}
	case "GENERIC":
		if s.toolResult && len(s.Content) > 0 {
			toolName := ""
			if s.toolCall != nil {
				toolName = s.toolCall.Name
			}
			if contexttelemetry.IsFileReadTool(toolName) {
				b.FilesBytes += int64(len(s.Content))
			} else {
				b.ToolsBytes += int64(len(s.Content))
			}
		}
	case "COMPACTION", "CONTEXT_COMPACTION", "CHECKPOINT":
		summary := cmp.Or(s.Summary, s.Content)
		sys := b.SystemBytes
		*b = contexttelemetry.CategoryBytes{SystemBytes: sys}
		if len(summary) > 0 {
			b.SummaryBytes = int64(len(summary))
		}
	}
}
