package claude

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type claudeCompactMetadata struct {
	Trigger    string `json:"trigger"`
	PreTokens  int64  `json:"preTokens"`
	PostTokens int64  `json:"postTokens"`
	PreSnake   int64  `json:"pre_tokens"`
	PostSnake  int64  `json:"post_tokens"`
}

type claudeTranscriptLine struct {
	Type                      string                 `json:"type"`
	Subtype                   string                 `json:"subtype"`
	UUID                      string                 `json:"uuid"`
	LogicalParentUUID         string                 `json:"logicalParentUuid"`
	SessionID                 string                 `json:"sessionId"`
	RequestSessionID          string                 `json:"requestSessionId"`
	ForkedFrom                json.RawMessage        `json:"forkedFrom"`
	AgentID                   string                 `json:"agentId"`
	Cwd                       string                 `json:"cwd"`
	GitBranch                 string                 `json:"gitBranch"`
	Version                   string                 `json:"version"`
	Entrypoint                string                 `json:"entrypoint"`
	Timestamp                 string                 `json:"timestamp"`
	PromptID                  string                 `json:"promptId"`
	RequestID                 string                 `json:"requestId"`
	RequestRef                string                 `json:"requestRef"`
	Effort                    string                 `json:"effort"`
	PerTurnEffort             string                 `json:"perTurnEffort"`
	QuerySource               string                 `json:"querySource"`
	IsMeta                    bool                   `json:"isMeta"`
	IsSidechain               bool                   `json:"isSidechain"`
	IsCompactSummary          bool                   `json:"isCompactSummary"`
	IsVisibleInTranscriptOnly bool                   `json:"isVisibleInTranscriptOnly"`
	IsAPIErrorMessage         bool                   `json:"isApiErrorMessage"`
	CompactMetadata           *claudeCompactMetadata `json:"compactMetadata"`
	CostUSD                   *float64               `json:"costUSD"`
	DurationMs                *int64                 `json:"durationMs"`
	ID                        string                 `json:"id"`
	Params                    json.RawMessage        `json:"params"`
	Message                   claudeMessageField     `json:"message"`
	PermissionDecision        *struct {
		Decision string `json:"decision"`
		Source   string `json:"source"`
	} `json:"permissionDecision"`
}

type claudeMessageField struct {
	null bool
	v    *claudeMessageEnvelope
}

func (m claudeMessageField) validContent(assistant bool) bool {
	if m.v == nil || m.null {
		return false
	}
	if len(m.v.Content) == 0 {
		return assistant && (m.v.Usage != nil || m.v.StopReason != "" || m.v.Model == "<synthetic>")
	}
	var blocks []claudeContentBlock
	return m.v.Content[0] == '"' || m.v.Content[0] == '[' && json.Unmarshal(m.v.Content, &blocks) == nil
}

func (m *claudeMessageField) UnmarshalJSON(b []byte) error {
	m.v = nil
	m.null = bytes.Equal(b, []byte("null"))
	if m.null {
		m.v = &claudeMessageEnvelope{}
		return nil
	}
	if len(b) == 0 || b[0] != '{' {
		return nil
	}
	var env claudeMessageEnvelope
	if json.Unmarshal(b, &env) == nil {
		m.v = &env
	}
	return nil
}

type claudeMessageEnvelope struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Content    json.RawMessage `json:"content"`
	Usage      *claudeUsage    `json:"usage"`
}

type claudeUsage struct {
	InputTokens              int64  `json:"input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
	Speed                    string `json:"speed"`
	CacheCreation            *struct {
		Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

type claudeContentSize int

func (s *claudeContentSize) UnmarshalJSON(b []byte) error {
	*s = claudeContentSize(len(bytes.TrimSpace(b)))
	return nil
}

type claudeContentBlock struct {
	Type      string            `json:"type"`
	Text      string            `json:"text"`
	Thinking  string            `json:"thinking"`
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Input     json.RawMessage   `json:"input"`
	ToolUseID string            `json:"tool_use_id"`
	IsError   bool              `json:"is_error"`
	Content   claudeContentSize `json:"content"`
}

func (p *claudeHistoryParser) recordAPIRequestMeta(rec *claudeTranscriptLine, defaultAgentID string) {
	if p.scanOnly || rec.ID == "" {
		return
	}
	var params struct {
		Model               string          `json:"model"`
		System              json.RawMessage `json:"system"`
		Tools               json.RawMessage `json:"tools"`
		CompactionThreshold int64           `json:"compaction_threshold"`
		OutputConfig        struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
	}
	_ = json.Unmarshal(rec.Params, &params)
	meta := claudeAPIRequestMeta{
		QuerySource:         rec.QuerySource,
		Effort:              params.OutputConfig.Effort,
		Model:               params.Model,
		SystemBytes:         int64(len(bytes.TrimSpace(params.System))),
		ToolsBytes:          int64(len(bytes.TrimSpace(params.Tools))),
		CompactionThreshold: params.CompactionThreshold,
	}
	if len(p.apiReqs) >= 512 {
		clear(p.apiReqs)
	}
	p.apiReqs[rec.ID] = meta
	if !contexttelemetry.IsAuxiliaryPurpose(rec.QuerySource) {
		agentID := cmp.Or(rec.AgentID, defaultAgentID)
		p.bytes.SetSystem(agentID, meta.SystemBytes)
		if meta.ToolsBytes > 0 && p.bytes.Snapshot(agentID).ToolsBytes == 0 {
			p.bytes.AddTools(agentID, meta.ToolsBytes)
		}
	}
}

func (p *claudeHistoryParser) loadSubagentMeta(subPath, agentID string) {
	if agentID == "" || !strings.HasSuffix(subPath, ".jsonl") {
		return
	}
	metaPath := strings.TrimSuffix(subPath, ".jsonl") + ".meta.json"
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return
	}
	var meta struct {
		AgentType     string `json:"agentType"`
		SubagentType  string `json:"subagentType"`
		AgentName     string `json:"agentName"`
		ParentAgentID string `json:"parentAgentId"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return
	}
	if p.subagentMeta == nil {
		p.subagentMeta = map[string]contexttelemetry.AgentIdentity{}
	}
	p.subagentMeta[agentID] = contexttelemetry.AgentIdentity{
		AgentID:       agentID,
		ParentAgentID: meta.ParentAgentID,
		AgentName:     cmp.Or(meta.AgentType, meta.SubagentType, meta.AgentName),
		IsSubagent:    true,
	}
}

func (p *claudeHistoryParser) agentIdentity(agentID string) contexttelemetry.AgentIdentity {
	if agentID == "" {
		return contexttelemetry.AgentIdentity{}
	}
	if meta, ok := p.subagentMeta[agentID]; ok {
		return meta
	}
	return contexttelemetry.AgentIdentity{
		AgentID:    agentID,
		IsSubagent: true,
	}
}

func (p *claudeHistoryParser) handleSystem(rec *claudeTranscriptLine, defaultAgentID string) error {
	agentID := cmp.Or(rec.AgentID, defaultAgentID)
	p.setCaveat(agentID, false)
	if rec.Subtype != "compact_boundary" {
		return nil
	}
	if err := p.flushPendingCall(); err != nil {
		return err
	}
	if p.activity != nil {
		p.activity(rec.Cwd, parseClaudeTime(rec.Timestamp))
	}
	if p.scanOnly {
		return p.holdOrAppendSupplemental(rec.Cwd, rec.GitBranch, agentID, nil, true)
	}
	ts := parseClaudeTime(rec.Timestamp)
	sid := cmp.Or(p.sessionID, rec.SessionID)
	p.bytes.Compact(agentID, 0)
	var pre, post int64
	var trigger string
	if rec.CompactMetadata != nil {
		trigger = contexttelemetry.NormalizeCompactionTrigger(rec.CompactMetadata.Trigger, nil)
		pre = cmp.Or(rec.CompactMetadata.PreTokens, rec.CompactMetadata.PreSnake)
		post = cmp.Or(rec.CompactMetadata.PostTokens, rec.CompactMetadata.PostSnake)
	}
	lr := contexttelemetry.BuildCompactionLog(contexttelemetry.CompactionEvent{
		TimeNano:       claudeTimeNano(ts),
		SessionID:      sid,
		MainAgent:      claudeTool,
		EvidenceSource: sourceClaudeTranscript,
		ItemID:         cmp.Or(rec.UUID, rec.LogicalParentUUID),
		Trigger:        trigger,
		PreTokens:      pre,
		PostTokens:     post,
		ContextWindow:  p.lastContextWindow[agentID],
		TurnID:         p.promptID,
		Model:          p.lastModel[agentID],
		Identity:       p.agentIdentity(agentID),
		Historical:     true,
	})
	return p.holdOrAppendSupplemental(rec.Cwd, rec.GitBranch, agentID, lr, true)
}

func (p *claudeHistoryParser) handleMetaUser(rec *claudeTranscriptLine, sid, agentID string, rawContent json.RawMessage, ts time.Time) error {
	meta := extractClaudeMetaContent(rawContent)
	if !p.scanOnly {
		p.bytes.AddMessages(agentID, meta.rawBytes)
	}
	p.setCaveat(agentID, rec.IsMeta && meta.isCaveat)
	if meta.skillText == "" {
		return nil
	}
	skills := contexttelemetry.ExtractPromptSkills(meta.skillText)
	if rec.IsMeta {
		if baseDirSkill := contexttelemetry.ExtractBaseDirSkill(meta.skillText); baseDirSkill != "" {
			if cmd := p.pendingCmd[agentID]; cmd != "" {
				delete(p.pendingCmd, agentID)
				if !slices.Contains(skills, cmd) && !slices.Contains(skills, baseDirSkill) {
					skills = append(skills, cmd)
				}
			}
		}
	}
	return p.emitSkillNames(rec.Cwd, rec.GitBranch, sid, agentID, p.promptID, skills, ts, true)
}

func (p *claudeHistoryParser) emitSkillNames(cwd, branch, sid, agentID, promptID string, skills []string, ts time.Time, hold bool) error {
	for _, skill := range skills {
		var lr *logspb.LogRecord
		if !p.scanOnly {
			lr = contexttelemetry.BuildSkillLoadedLog(contexttelemetry.SkillLoadedEvent{
				TimeNano:       claudeTimeNano(ts),
				SessionID:      sid,
				MainAgent:      claudeTool,
				EvidenceSource: sourceClaudeTranscript,
				SkillName:      skill,
				SkillSource:    semconv.TermaSkillSourcePrompt,
				TurnID:         promptID,
				Identity:       p.agentIdentity(agentID),
				Historical:     true,
			})
		}
		var err error
		if hold {
			err = p.holdOrAppendSupplemental(cwd, branch, agentID, lr, false)
		} else {
			err = p.appendSupplemental(cwd, branch, lr)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *claudeHistoryParser) holdOrAppendSupplemental(cwd, branch, agentID string, lr *logspb.LogRecord, isCompaction bool) error {
	if agentID == "" && !p.native {
		p.heldSupp = append(p.heldSupp, claudeHeldSupp{
			cwd:          cwd,
			branch:       branch,
			lr:           lr,
			afterPrompt:  len(p.held),
			isCompaction: isCompaction,
		})
		return nil
	}
	return p.appendSupplemental(cwd, branch, lr)
}

func (p *claudeHistoryParser) emitToolSkill(cwd, branch, sid, agentID, promptID, toolUseID string, tool claudePendingTool, ts time.Time) (string, error) {
	skill, ok := contexttelemetry.ExtractToolSkill(tool.Name, tool.InputJSON)
	if !ok {
		return "", nil
	}
	var lr *logspb.LogRecord
	if !p.scanOnly {
		lr = contexttelemetry.BuildSkillLoadedLog(contexttelemetry.SkillLoadedEvent{
			TimeNano:       claudeTimeNano(ts),
			SessionID:      sid,
			MainAgent:      claudeTool,
			EvidenceSource: sourceClaudeTranscript,
			SkillName:      skill,
			SkillSource:    semconv.TermaSkillSourceTool,
			TurnID:         promptID,
			ToolCallID:     toolUseID,
			ToolName:       tool.Name,
			Identity:       p.agentIdentity(agentID),
			Historical:     true,
		})
	}
	if err := p.appendSupplemental(cwd, branch, lr); err != nil {
		return "", err
	}
	return skill, nil
}

func (p *claudeHistoryParser) appendSupplemental(cwd, branch string, lr *logspb.LogRecord) error {
	if p.segStarted && (cwd != p.segCwd || (branch != "" && p.segBranch != "" && branch != p.segBranch)) {
		if err := p.flushSegment(); err != nil {
			return err
		}
	}
	p.segStarted = true
	p.segCwd = cmp.Or(cwd, p.segCwd)
	p.segBranch = cmp.Or(p.segBranch, branch)
	if !p.scanOnly {
		p.suppRecords = append(p.suppRecords, lr)
	}
	p.suppCount++
	if p.suppCount >= claudeMaxSegRecords {
		return p.flushSegment()
	}
	return nil
}

func extractClaudeTextBytes(raw json.RawMessage) ([]string, int64) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, 0
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return []string{text}, int64(len(text))
		}
		return nil, 0
	}
	if trimmed[0] == '[' {
		var blocks []claudeContentBlock
		if json.Unmarshal(raw, &blocks) == nil {
			var parts []string
			var n int64
			for _, b := range blocks {
				if b.Text != "" {
					parts = append(parts, b.Text)
					n += int64(len(b.Text))
				}
			}
			return parts, n
		}
	}
	return nil, int64(len(trimmed))
}

func claudeTimeNano(ts time.Time) uint64 {
	if ts.IsZero() || ts.UnixNano() <= 0 {
		return 0
	}
	return uint64(ts.UnixNano())
}
