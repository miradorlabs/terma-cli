package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const claudeInferenceGeoUnknown = "not_available"

var claudeCallResponseStateDir = hookrun.AgentStateDir(name, "call-responses")

type claudeCallResponse struct {
	RequestID           string
	ThinkingTokens      *int64
	Model               string
	StopReason          string
	ServiceTier         string
	InferenceGeo        string
	QuerySource         string
	IsSidechain         bool
	CompactionThreshold int64
	Bytes               contexttelemetry.CategoryBytes
	Time                time.Time
}

type claudeTranscriptCompaction struct {
	ItemID        string
	Trigger       string
	PreTokens     int64
	PostTokens    int64
	ContextWindow int64
	Model         string
	Time          time.Time
}

type claudeTranscriptSkill struct {
	Name       string
	Source     string
	ToolCallID string
	ToolName   string
	Time       time.Time
}

type claudePendingToolUse struct {
	Name  string `json:"name"`
	Skill string `json:"skill,omitempty"`
}

type claudeLiveScan struct {
	Calls       []claudeCallResponse
	Compactions []claudeTranscriptCompaction
	Skills      []claudeTranscriptSkill
}

type claudeAssistantRecord struct {
	Type             string                 `json:"type"`
	Subtype          string                 `json:"subtype"`
	UUID             string                 `json:"uuid"`
	LogicalParentID  string                 `json:"logicalParentUuid"`
	SessionID        string                 `json:"sessionId"`
	RequestSessionID string                 `json:"requestSessionId"`
	ForkedFrom       json.RawMessage        `json:"forkedFrom"`
	AgentID          string                 `json:"agentId"`
	RequestID        string                 `json:"requestId"`
	RequestRef       string                 `json:"requestRef"`
	ID               string                 `json:"id"`
	QuerySource      string                 `json:"querySource"`
	IsMeta           bool                   `json:"isMeta"`
	IsSidechain      bool                   `json:"isSidechain"`
	IsCompactSummary bool                   `json:"isCompactSummary"`
	IsVisibleOnly    bool                   `json:"isVisibleInTranscriptOnly"`
	CompactMetadata  *claudeCompactMetadata `json:"compactMetadata"`
	Params           json.RawMessage        `json:"params"`
	Timestamp        time.Time              `json:"timestamp"`
	Message          struct {
		Model      string          `json:"model"`
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
		Usage      struct {
			ServiceTier         string `json:"service_tier"`
			InferenceGeo        string `json:"inference_geo"`
			OutputTokensDetails *struct {
				ThinkingTokens *int64 `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	} `json:"message"`
}

type callResponseState struct {
	Offset            int64                           `json:"offset"`
	Bytes             contexttelemetry.CategoryBytes  `json:"bytes"`
	LastModel         string                          `json:"last_model,omitempty"`
	LastContextWindow int64                           `json:"last_context_window,omitempty"`
	ToolUses          map[string]claudePendingToolUse `json:"tool_uses,omitempty"`
	Native            bool                            `json:"native,omitempty"`
	UnmarkedCopies    bool                            `json:"unmarked_copies,omitempty"`
	PendingCmd        string                          `json:"pending_cmd,omitempty"`
	HeldPrompts       int                             `json:"held_prompts,omitempty"`
	HeldSkills        []claudeHeldLiveSkill           `json:"held_skills,omitempty"`
	AfterCaveat       bool                            `json:"after_caveat,omitempty"`
}

func captureClaudeCallResponses(e hookrun.Env, r *hookrun.Repo, sessionID, transcript string) {
	captureClaudeCallResponsesForAgent(e, r, sessionID, transcript, contexttelemetry.AgentIdentity{})
}

func captureClaudeCallResponsesForAgent(e hookrun.Env, r *hookrun.Repo, sessionID, transcript string, id contexttelemetry.AgentIdentity) {
	if transcript == "" || e.Spool == nil || !session.ValidID(sessionID) || !titleConsented(e.Consent(r)) {
		return
	}
	dir := filepath.Join(e.StateDir, claudeCallResponseStateDir)
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	path := filepath.Join(dir, hookrun.EvidenceID(transcript)+".json")
	unlock, err := hookrun.LockEvidence(path + ".lock")
	if err != nil {
		return
	}
	defer unlock()
	var last callResponseState
	b, readErr := os.ReadFile(path)
	if readErr == nil && json.Unmarshal(b, &last) != nil {
		last = callResponseState{}
	}
	scan, err := scanClaudeTranscript(transcript, sessionID, &last, id.IsSubagent)
	if err != nil {
		e.Logf("call responses: %v", err)
		return
	}
	for _, comp := range scan.Compactions {
		attrs := contexttelemetry.BuildCompactionAttrs(contexttelemetry.CompactionEvent{
			TimeNano:       uint64(max(0, comp.Time.UnixNano())),
			SessionID:      sessionID,
			MainAgent:      claudeTool,
			EvidenceSource: sourceClaudeTranscript,
			ItemID:         comp.ItemID,
			Trigger:        comp.Trigger,
			PreTokens:      comp.PreTokens,
			PostTokens:     comp.PostTokens,
			ContextWindow:  comp.ContextWindow,
			Model:          comp.Model,
			Identity:       id,
		})
		if !e.EmitFor(r, spool.Event{Time: comp.Time, Name: semconv.TermaCompactionEvent, SessionID: sessionID, Attrs: attrs}) {
			return
		}
	}
	for _, sk := range scan.Skills {
		attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
			SessionID:      sessionID,
			MainAgent:      claudeTool,
			EvidenceSource: sourceClaudeTranscript,
			SkillName:      sk.Name,
			SkillSource:    sk.Source,
			ToolCallID:     sk.ToolCallID,
			ToolName:       sk.ToolName,
			Identity:       id,
		})
		if !e.EmitFor(r, spool.Event{Time: sk.Time, Name: semconv.TermaSkillLoadedEvent, SessionID: sessionID, Attrs: attrs}) {
			return
		}
	}
	for _, c := range scan.Calls {
		attrs := map[string]any{
			semconv.GenAIMainAgentNameKey:         claudeTool,
			semconv.TermaEvidenceSourceKey:        sourceClaudeTranscript,
			semconv.GenAIResponseFinishReasonsKey: []string{c.StopReason},
		}
		hookrun.BoundedAttr(attrs, semconv.TermaModelCallIDKey, c.RequestID)
		if attrs[semconv.TermaModelCallIDKey] == nil {
			continue
		}
		if c.ThinkingTokens != nil {
			attrs[semconv.GenAIUsageReasoningOutputTokensKey] = *c.ThinkingTokens
		}
		hookrun.BoundedAttr(attrs, semconv.GenAIResponseModelKey, c.Model)
		hookrun.BoundedAttr(attrs, semconv.TermaResponseServiceTierKey, c.ServiceTier)
		hookrun.BoundedAttr(attrs, semconv.TermaResponseInferenceGeoKey, c.InferenceGeo)
		contexttelemetry.ApplyContextWindowMap(attrs, contexttelemetry.ClaudeContextWindow(c.Model), c.CompactionThreshold)
		id.ApplyMap(attrs)
		isAux := contexttelemetry.IsAuxiliaryPurpose(c.QuerySource) || (c.IsSidechain && !id.IsSubagent)
		contexttelemetry.ApplyCallCategoryMap(attrs, isAux)
		if !isAux {
			c.Bytes.ApplyMap(attrs)
		}
		if !e.EmitFor(r, spool.Event{Time: c.Time, Name: semconv.TermaModelCallResponseEvent, SessionID: sessionID, Attrs: attrs}) {
			return
		}
	}
	if b, err := json.Marshal(last); err == nil {
		if err := hookrun.WriteState(path, b); err != nil {
			e.Logf("call response state: %v", err)
		}
	}
	if os.IsNotExist(readErr) {
		hookrun.PruneState(dir, e.Time().Add(-spool.MaxAge))
	}
}

func readCallResponses(path string, offset int64) ([]claudeCallResponse, int64, error) {
	state := callResponseState{Offset: offset}
	scan, err := scanClaudeTranscript(path, "", &state, false)
	return scan.Calls, state.Offset, err
}
