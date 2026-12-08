package claude

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type claudeHeldLiveSkill struct {
	Skill       claudeTranscriptSkill `json:"skill"`
	AfterPrompt int                   `json:"after_prompt"`
}

type claudeLiveScanner struct {
	sessionID       string
	isSubagent      bool
	state           *callResponseState
	out             claudeLiveScan
	index           map[string]int
	apiMeta         map[string]claudeAPIRequestMeta
	heldCompactions []claudeTranscriptCompaction
}

func scanClaudeTranscript(path, sessionID string, state *callResponseState, isSubagent bool) (claudeLiveScan, error) {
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
	s := &claudeLiveScanner{
		sessionID:  sessionID,
		isSubagent: isSubagent,
		state:      state,
		index:      map[string]int{},
		apiMeta:    map[string]claudeAPIRequestMeta{},
	}
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				s.finish()
				return s.out, nil
			}
			return s.out, err
		}
		state.Offset += int64(len(line))
		s.handleLine(line)
	}
}

func (s *claudeLiveScanner) handleLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return
	}
	var rec claudeAssistantRecord
	if json.Unmarshal(trimmed, &rec) != nil {
		return
	}
	if !s.isSubagent && claudeCopiedFromOtherSession(s.sessionID, rec.SessionID, rec.RequestSessionID, rec.ForkedFrom) {
		s.skipCopiedLine(&rec)
		return
	}
	switch rec.Type {
	case "api-request":
		s.handleAPIRequest(&rec)
	case "system":
		s.handleSystem(&rec)
	case "user":
		s.handleUser(&rec)
	case "assistant":
		s.handleAssistant(&rec)
	}
}

func (s *claudeLiveScanner) skipCopiedLine(rec *claudeAssistantRecord) {
	s.state.AfterCaveat = false
	if rec.Type != "assistant" {
		return
	}
	s.heldCompactions = nil
	s.state.HeldPrompts = 0
	s.state.HeldSkills = nil
	s.state.PendingCmd = ""
	clear(s.state.ToolUses)
	s.state.UnmarkedCopies = !claudeForkedFromOtherSession(s.sessionID, rec.ForkedFrom) && !claudeOtherSession(s.sessionID, rec.SessionID)
}

func (s *claudeLiveScanner) startNativeTurns() {
	if s.isSubagent || s.state.Native {
		return
	}
	s.state.Native = true
	s.releaseHeld(true)
}

func (s *claudeLiveScanner) finish() {
	if s.isSubagent || s.state.Native {
		return
	}
	s.releaseHeld(false)
}

func (s *claudeLiveScanner) releaseHeld(native bool) {
	heldComp := s.heldCompactions
	s.heldCompactions = nil
	if s.state.UnmarkedCopies {
		if !native {
			return
		}
		prompts := s.state.HeldPrompts
		minAfter := prompts
		if prompts == 1 {
			minAfter = 0
		}
		heldSkills := s.state.HeldSkills
		s.state.HeldPrompts = 0
		s.state.HeldSkills = nil
		for _, hs := range heldSkills {
			if prompts > 0 && hs.AfterPrompt >= minAfter {
				s.out.Skills = append(s.out.Skills, hs.Skill)
			}
		}
		return
	}
	heldSkills := s.state.HeldSkills
	s.state.HeldPrompts = 0
	s.state.HeldSkills = nil
	s.out.Compactions = append(s.out.Compactions, heldComp...)
	for _, hs := range heldSkills {
		s.out.Skills = append(s.out.Skills, hs.Skill)
	}
}

func (s *claudeLiveScanner) recordHeldPrompt() {
	if s.isSubagent || s.state.Native {
		return
	}
	s.state.HeldPrompts++
	if s.state.UnmarkedCopies && s.state.HeldPrompts > 1 {
		s.state.HeldSkills = nil
	}
}

func (s *claudeLiveScanner) addCompaction(comp claudeTranscriptCompaction) {
	if !s.isSubagent && !s.state.Native {
		s.heldCompactions = append(s.heldCompactions, comp)
		return
	}
	s.out.Compactions = append(s.out.Compactions, comp)
}

func (s *claudeLiveScanner) addSkill(sk claudeTranscriptSkill) {
	if !s.isSubagent && !s.state.Native {
		s.state.HeldSkills = append(s.state.HeldSkills, claudeHeldLiveSkill{Skill: sk, AfterPrompt: s.state.HeldPrompts})
		return
	}
	s.out.Skills = append(s.out.Skills, sk)
}

func (s *claudeLiveScanner) inlineSubagent(rec *claudeAssistantRecord) bool {
	return !s.isSubagent && rec.AgentID != ""
}

func (s *claudeLiveScanner) clearCaveat(rec *claudeAssistantRecord) {
	if !s.inlineSubagent(rec) {
		s.state.AfterCaveat = false
	}
}

func (s *claudeLiveScanner) handleAPIRequest(rec *claudeAssistantRecord) {
	if rec.ID == "" {
		return
	}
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
	if len(s.apiMeta) >= 256 {
		clear(s.apiMeta)
	}
	s.apiMeta[rec.ID] = meta
	if !contexttelemetry.IsAuxiliaryPurpose(rec.QuerySource) {
		if meta.SystemBytes > 0 {
			s.state.Bytes.SystemBytes = meta.SystemBytes
		}
		if meta.ToolsBytes > 0 && s.state.Bytes.ToolsBytes == 0 {
			s.state.Bytes.ToolsBytes = meta.ToolsBytes
		}
	}
}

func (s *claudeLiveScanner) handleSystem(rec *claudeAssistantRecord) {
	s.clearCaveat(rec)
	if rec.Subtype != "compact_boundary" {
		return
	}
	sys := s.state.Bytes.SystemBytes
	s.state.Bytes = contexttelemetry.CategoryBytes{SystemBytes: sys}
	var pre, post int64
	var trigger string
	if rec.CompactMetadata != nil {
		trigger = contexttelemetry.NormalizeCompactionTrigger(rec.CompactMetadata.Trigger, nil)
		pre = cmp.Or(rec.CompactMetadata.PreTokens, rec.CompactMetadata.PreSnake)
		post = cmp.Or(rec.CompactMetadata.PostTokens, rec.CompactMetadata.PostSnake)
	}
	s.addCompaction(claudeTranscriptCompaction{
		ItemID:        cmp.Or(rec.UUID, rec.LogicalParentID),
		Trigger:       trigger,
		PreTokens:     pre,
		PostTokens:    post,
		ContextWindow: s.state.LastContextWindow,
		Model:         s.state.LastModel,
		Time:          rec.Timestamp,
	})
}

func (s *claudeLiveScanner) handleUser(rec *claudeAssistantRecord) {
	inlineSub := s.inlineSubagent(rec)
	if rec.IsCompactSummary {
		s.clearCaveat(rec)
		_, n := extractClaudeTextBytes(rec.Message.Content)
		s.state.Bytes.SummaryBytes += n
		return
	}
	if rec.IsMeta || rec.IsVisibleOnly {
		meta := extractClaudeMetaContent(rec.Message.Content)
		s.state.Bytes.MessagesBytes += meta.rawBytes
		if inlineSub {
			return
		}
		s.state.AfterCaveat = rec.IsMeta && meta.isCaveat
		skills := contexttelemetry.ExtractPromptSkills(meta.skillText)
		if rec.IsMeta {
			if baseDirSkill := contexttelemetry.ExtractBaseDirSkill(meta.skillText); baseDirSkill != "" {
				if cmd := s.state.PendingCmd; cmd != "" {
					s.state.PendingCmd = ""
					if !slices.Contains(skills, cmd) && !slices.Contains(skills, baseDirSkill) {
						skills = append(skills, cmd)
					}
				}
			}
		}
		for _, sk := range skills {
			s.addSkill(claudeTranscriptSkill{Name: sk, Source: semconv.TermaSkillSourcePrompt, Time: rec.Timestamp})
		}
		return
	}
	afterCaveat := s.state.AfterCaveat && !inlineSub
	s.clearCaveat(rec)
	raw := bytes.TrimSpace(rec.Message.Content)
	if len(raw) == 0 {
		return
	}
	var row claudeUserRow
	switch raw[0] {
	case '"':
		row = classifyClaudeUserString(raw, afterCaveat)
	case '[':
		var blocks []claudeContentBlock
		if json.Unmarshal(raw, &blocks) != nil {
			return
		}
		for _, blk := range blocks {
			if blk.Type != "tool_result" {
				continue
			}
			n := int64(len(bytes.TrimSpace(blk.Content)))
			tu := s.state.ToolUses[blk.ToolUseID]
			delete(s.state.ToolUses, blk.ToolUseID)
			if contexttelemetry.IsFileReadTool(tu.Name) {
				s.state.Bytes.FilesBytes += n
			} else {
				s.state.Bytes.ToolsBytes += n
			}
			if tu.Skill != "" && !blk.IsError {
				s.addSkill(claudeTranscriptSkill{
					Name: tu.Skill, Source: semconv.TermaSkillSourceTool,
					ToolCallID: blk.ToolUseID, ToolName: tu.Name, Time: rec.Timestamp,
				})
			}
		}
		row = classifyClaudeUserBlocks(blocks, afterCaveat)
	default:
		return
	}
	s.state.Bytes.MessagesBytes += row.rawBytes
	if inlineSub {
		return
	}
	switch {
	case row.displayText != "":
		s.state.PendingCmd = row.cmdName
		s.recordHeldPrompt()
		for _, sk := range row.skills {
			s.addSkill(claudeTranscriptSkill{Name: sk, Source: semconv.TermaSkillSourcePrompt, Time: rec.Timestamp})
		}
	case row.sawBuiltin:
		s.state.PendingCmd = ""
		s.recordHeldPrompt()
	}
}

func (s *claudeLiveScanner) handleAssistant(rec *claudeAssistantRecord) {
	s.clearCaveat(rec)
	if rec.Message.Model == "<synthetic>" {
		return
	}
	if !s.inlineSubagent(rec) {
		s.state.PendingCmd = ""
	}
	if rec.Message.Model != "" {
		s.startNativeTurns()
	}
	meta := s.apiMeta[rec.RequestRef]
	querySource := cmp.Or(rec.QuerySource, meta.QuerySource)
	isAux := contexttelemetry.IsAuxiliaryPurpose(querySource) || (rec.IsSidechain && !s.isSubagent)
	if !isAux {
		if m := cmp.Or(rec.Message.Model, meta.Model); m != "" {
			s.state.LastModel = m
			s.state.LastContextWindow = contexttelemetry.ClaudeContextWindow(m)
		}
		raw := bytes.TrimSpace(rec.Message.Content)
		if len(raw) > 0 && raw[0] == '[' {
			var blocks []claudeContentBlock
			if json.Unmarshal(raw, &blocks) == nil {
				for _, blk := range blocks {
					switch blk.Type {
					case "text":
						s.state.Bytes.MessagesBytes += int64(len(blk.Text))
					case "thinking":
						s.state.Bytes.MessagesBytes += int64(len(blk.Thinking))
					case "tool_use":
						s.state.Bytes.ToolsBytes += int64(len(compactRawJSON(blk.Input)))
						if blk.ID != "" {
							if len(s.state.ToolUses) >= 256 {
								clear(s.state.ToolUses)
							}
							sk, _ := contexttelemetry.ExtractToolSkill(blk.Name, string(blk.Input))
							s.state.ToolUses[blk.ID] = claudePendingToolUse{Name: blk.Name, Skill: sk}
						}
					}
				}
			}
		}
	}
	if rec.RequestID == "" || rec.Message.StopReason == "" {
		return
	}
	i, seen := s.index[rec.RequestID]
	if !seen {
		i = len(s.out.Calls)
		s.index[rec.RequestID] = i
		s.out.Calls = append(s.out.Calls, claudeCallResponse{
			RequestID:           rec.RequestID,
			QuerySource:         querySource,
			IsSidechain:         rec.IsSidechain,
			CompactionThreshold: meta.CompactionThreshold,
			Bytes:               s.state.Bytes,
			Time:                rec.Timestamp,
		})
	}
	c, u := &s.out.Calls[i], rec.Message.Usage
	c.StopReason = rec.Message.StopReason
	c.Model = cmp.Or(rec.Message.Model, meta.Model, c.Model)
	c.QuerySource = cmp.Or(querySource, c.QuerySource)
	if rec.IsSidechain {
		c.IsSidechain = true
	}
	if meta.CompactionThreshold > 0 {
		c.CompactionThreshold = meta.CompactionThreshold
	}
	c.Bytes = s.state.Bytes
	c.ServiceTier = cmp.Or(u.ServiceTier, c.ServiceTier)
	if u.InferenceGeo != claudeInferenceGeoUnknown {
		c.InferenceGeo = cmp.Or(u.InferenceGeo, c.InferenceGeo)
	}
	if d := u.OutputTokensDetails; d != nil && d.ThinkingTokens != nil && *d.ThinkingTokens >= 0 {
		c.ThinkingTokens = d.ThinkingTokens
	}
}
