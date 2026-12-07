package claude

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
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
	scan, err := scanClaudeTranscript(transcript, &last, id.IsSubagent)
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
		attrs[semconv.TermaCallCategoryKey] = contexttelemetry.CallCategory(isAux)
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
	scan, err := scanClaudeTranscript(path, &state, false)
	return scan.Calls, state.Offset, err
}

func scanClaudeTranscript(path string, state *callResponseState, isSubagent bool) (claudeLiveScan, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return claudeLiveScan{}, nil
	}
	if err != nil {
		return claudeLiveScan{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return claudeLiveScan{}, err
	}
	if state.Offset > info.Size() {
		*state = callResponseState{}
	}
	if _, err := f.Seek(state.Offset, io.SeekStart); err != nil {
		return claudeLiveScan{}, err
	}
	if state.ToolUses == nil {
		state.ToolUses = map[string]claudePendingToolUse{}
	}
	var out claudeLiveScan
	index := map[string]int{}
	apiMeta := map[string]claudeAPIRequestMeta{}
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
		state.Offset += int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var rec claudeAssistantRecord
		if json.Unmarshal(trimmed, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "api-request":
			if rec.ID != "" {
				var params struct {
					Model               string          `json:"model"`
					System              json.RawMessage `json:"system"`
					Tools               json.RawMessage `json:"tools"`
					CompactionThreshold int64           `json:"compaction_threshold"`
				}
				_ = json.Unmarshal(rec.Params, &params)
				meta := claudeAPIRequestMeta{
					QuerySource:         rec.QuerySource,
					Model:               params.Model,
					SystemBytes:         int64(len(bytes.TrimSpace(params.System))),
					ToolsBytes:          int64(len(bytes.TrimSpace(params.Tools))),
					CompactionThreshold: params.CompactionThreshold,
				}
				if len(apiMeta) >= 256 {
					clear(apiMeta)
				}
				apiMeta[rec.ID] = meta
				if !contexttelemetry.IsAuxiliaryPurpose(rec.QuerySource) {
					if meta.SystemBytes > 0 {
						state.Bytes.SystemBytes = meta.SystemBytes
					}
					if meta.ToolsBytes > 0 && state.Bytes.ToolsBytes == 0 {
						state.Bytes.ToolsBytes = meta.ToolsBytes
					}
				}
			}
		case "system":
			if rec.Subtype == "compact_boundary" {
				sys := state.Bytes.SystemBytes
				state.Bytes = contexttelemetry.CategoryBytes{SystemBytes: sys}
				var pre, post int64
				var trigger string
				if rec.CompactMetadata != nil {
					trigger = contexttelemetry.NormalizeCompactionTrigger(rec.CompactMetadata.Trigger, nil)
					pre = cmp.Or(rec.CompactMetadata.PreTokens, rec.CompactMetadata.PreSnake)
					post = cmp.Or(rec.CompactMetadata.PostTokens, rec.CompactMetadata.PostSnake)
				}
				out.Compactions = append(out.Compactions, claudeTranscriptCompaction{
					ItemID:        cmp.Or(rec.UUID, rec.LogicalParentID),
					Trigger:       trigger,
					PreTokens:     pre,
					PostTokens:    post,
					ContextWindow: state.LastContextWindow,
					Model:         state.LastModel,
					Time:          rec.Timestamp,
				})
			}
		case "user":
			if rec.IsCompactSummary {
				_, n := extractClaudeTextBytes(rec.Message.Content)
				state.Bytes.SummaryBytes += n
				continue
			}
			if rec.IsMeta || rec.IsVisibleOnly {
				text, n := extractClaudeTextBytes(rec.Message.Content)
				state.Bytes.SystemBytes += n
				for _, sk := range contexttelemetry.ExtractPromptSkills(text) {
					out.Skills = append(out.Skills, claudeTranscriptSkill{Name: sk, Source: semconv.TermaSkillSourcePrompt, Time: rec.Timestamp})
				}
				continue
			}
			raw := bytes.TrimSpace(rec.Message.Content)
			if len(raw) == 0 {
				continue
			}
			if raw[0] == '"' {
				var text string
				if json.Unmarshal(raw, &text) == nil {
					state.Bytes.MessagesBytes += int64(len(text))
					for _, sk := range contexttelemetry.ExtractPromptSkills(text) {
						out.Skills = append(out.Skills, claudeTranscriptSkill{Name: sk, Source: semconv.TermaSkillSourcePrompt, Time: rec.Timestamp})
					}
				}
				continue
			}
			if raw[0] == '[' {
				var blocks []claudeContentBlock
				if json.Unmarshal(raw, &blocks) == nil {
					for _, blk := range blocks {
						switch blk.Type {
						case "text":
							state.Bytes.MessagesBytes += int64(len(blk.Text))
							for _, sk := range contexttelemetry.ExtractPromptSkills(blk.Text) {
								out.Skills = append(out.Skills, claudeTranscriptSkill{Name: sk, Source: semconv.TermaSkillSourcePrompt, Time: rec.Timestamp})
							}
						case "tool_result":
							n := int64(len(bytes.TrimSpace(blk.Content)))
							tu := state.ToolUses[blk.ToolUseID]
							delete(state.ToolUses, blk.ToolUseID)
							if contexttelemetry.IsFileReadTool(tu.Name) {
								state.Bytes.FilesBytes += n
							} else {
								state.Bytes.ToolsBytes += n
							}
							if tu.Skill != "" && !blk.IsError {
								out.Skills = append(out.Skills, claudeTranscriptSkill{
									Name: tu.Skill, Source: semconv.TermaSkillSourceTool,
									ToolCallID: blk.ToolUseID, ToolName: tu.Name, Time: rec.Timestamp,
								})
							}
						}
					}
				}
			}
		case "assistant":
			if rec.Message.Model == "<synthetic>" {
				continue
			}
			meta := apiMeta[rec.RequestRef]
			querySource := cmp.Or(rec.QuerySource, meta.QuerySource)
			isAux := contexttelemetry.IsAuxiliaryPurpose(querySource) || (rec.IsSidechain && !isSubagent)
			if !isAux {
				if rec.Message.Model != "" {
					state.LastModel = rec.Message.Model
					if win := contexttelemetry.ClaudeContextWindow(rec.Message.Model); win > 0 {
						state.LastContextWindow = win
					}
				}
				raw := bytes.TrimSpace(rec.Message.Content)
				if len(raw) > 0 && raw[0] == '[' {
					var blocks []claudeContentBlock
					if json.Unmarshal(raw, &blocks) == nil {
						for _, blk := range blocks {
							switch blk.Type {
							case "text":
								state.Bytes.MessagesBytes += int64(len(blk.Text))
							case "thinking":
								state.Bytes.MessagesBytes += int64(len(blk.Thinking))
							case "tool_use":
								state.Bytes.ToolsBytes += int64(len(compactRawJSON(blk.Input)))
								if blk.ID != "" {
									if len(state.ToolUses) >= 256 {
										clear(state.ToolUses)
									}
									sk, _ := contexttelemetry.ExtractToolSkill(blk.Name, string(blk.Input))
									state.ToolUses[blk.ID] = claudePendingToolUse{Name: blk.Name, Skill: sk}
								}
							}
						}
					}
				}
			}
			if rec.RequestID == "" || rec.Message.StopReason == "" {
				continue
			}
			i, seen := index[rec.RequestID]
			if !seen {
				i = len(out.Calls)
				index[rec.RequestID] = i
				out.Calls = append(out.Calls, claudeCallResponse{
					RequestID:           rec.RequestID,
					QuerySource:         querySource,
					IsSidechain:         rec.IsSidechain,
					CompactionThreshold: meta.CompactionThreshold,
					Bytes:               state.Bytes,
					Time:                rec.Timestamp,
				})
			}
			c, u := &out.Calls[i], rec.Message.Usage
			c.StopReason = rec.Message.StopReason
			c.Model = cmp.Or(rec.Message.Model, meta.Model, c.Model)
			c.QuerySource = cmp.Or(querySource, c.QuerySource)
			if rec.IsSidechain {
				c.IsSidechain = true
			}
			if meta.CompactionThreshold > 0 {
				c.CompactionThreshold = meta.CompactionThreshold
			}
			c.Bytes = state.Bytes
			c.ServiceTier = cmp.Or(u.ServiceTier, c.ServiceTier)
			if u.InferenceGeo != claudeInferenceGeoUnknown {
				c.InferenceGeo = cmp.Or(u.InferenceGeo, c.InferenceGeo)
			}
			if d := u.OutputTokensDetails; d != nil && d.ThinkingTokens != nil && *d.ThinkingTokens >= 0 {
				c.ThinkingTokens = d.ThinkingTokens
			}
		}
	}
}
