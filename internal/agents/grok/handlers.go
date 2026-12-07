package grok

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type grokHookInput struct {
	SessionID      string          `json:"session_id"`
	Cwd            string          `json:"cwd"`
	Source         string          `json:"source"`
	Prompt         string          `json:"prompt"`
	PromptID       string          `json:"promptId"`
	ToolName       string          `json:"tool_name"`
	ToolUseID      string          `json:"tool_use_id"`
	ToolInput      json.RawMessage `json:"tool_input"`
	ToolResponse   json.RawMessage `json:"tool_response"`
	SubagentID     string          `json:"subagentId"`
	SubagentType   string          `json:"subagentType"`
	TranscriptPath string          `json:"transcript_path"`
}

func (in *grokHookInput) child() bool { return in.SubagentType != "" }

func (in *grokHookInput) liveIdentity() contexttelemetry.AgentIdentity {
	if !in.child() {
		return contexttelemetry.AgentIdentity{}
	}
	id := contexttelemetry.AgentIdentity{
		AgentID:    in.SessionID,
		IsSubagent: true,
	}
	if hookrun.ShortLabel(in.SubagentType) {
		id.AgentName = in.SubagentType
	}
	return id
}

func (in *grokHookInput) toolFilePath() string {
	var parsed struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if len(in.ToolInput) == 0 || json.Unmarshal(in.ToolInput, &parsed) != nil {
		return ""
	}
	return cmp.Or(parsed.FilePath, parsed.Path)
}

func readInput(r io.Reader) (*grokHookInput, error) {
	in, err := hookrun.ReadInput[grokHookInput](r)
	if err != nil {
		return nil, err
	}
	if in.SessionID == "" {
		return nil, errors.New("hook input has no session_id")
	}
	return in, nil
}

func sessionStart(ctx context.Context, env hookrun.Env) error {
	in, err := readInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	sess := env.NewSession(r, in.SessionID, name, "")
	if in.child() {
		env.PruneManifests(r, sess.UpdatedAt)
		extra := map[string]any{}
		in.liveIdentity().ApplyMap(extra)
		env.EmitStart(r, sess, extra)
		return nil
	}
	env.Announce(r, sess, nil)
	env.PruneSubagents(subagentDir)
	return nil
}

func sessionEnd(ctx context.Context, env hookrun.Env) error {
	in, err := readInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	captureTitle(env, r, in)
	env.EndSession(r, in.SessionID, name)
	return nil
}

func stop(ctx context.Context, env hookrun.Env) error {
	in, err := readInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !titled(in) {
		return nil
	}
	if r, ok := env.Open(ctx, in.SessionID, in.Cwd); ok {
		captureTitle(env, r, in)
	}
	return nil
}

func postToolUse(ctx context.Context, env hookrun.Env) error {
	in, err := readInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	switch in.ToolName {
	case toolSpawnSubagent, toolTaskOutput, toolKillTask:
		subagentTool(ctx, env, in)
		return nil
	}
	if !session.ValidID(in.SessionID) {
		return nil
	}
	filePath := in.toolFilePath()
	skillName := ""
	if !grokHookToolFailed(in.ToolResponse) {
		skillName = extractGrokLiveToolSkill(in, filePath)
	}
	isEdit := filePath != "" && editsApplied(in.ToolResponse)
	if skillName == "" && !isEdit {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	if skillName != "" {
		skillAttrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
			MainAgent:      name,
			EvidenceSource: "grok_hook",
			SkillName:      skillName,
			SkillSource:    semconv.TermaSkillSourceTool,
			ToolCallID:     in.ToolUseID,
			ToolName:       in.ToolName,
			Identity:       in.liveIdentity(),
		})
		env.EmitFor(r, spool.Event{Name: semconv.TermaSkillLoadedEvent, SessionID: in.SessionID, Attrs: skillAttrs})
	}
	if !isEdit {
		return nil
	}
	attrs := map[string]any{}
	if in.child() {
		attrs = hookrun.AgentAttrs(attrs, in.SessionID, in.SubagentType)
		attrs[semconv.TermaAgentIsSubagentKey] = true
		attrs[semconv.TermaAgentTypeKey] = hookrun.SubagentType(in.SubagentType)
	}
	hookrun.BoundedAttr(attrs, semconv.GenAIToolCallIDKey, in.ToolUseID)
	env.Touch(r, session.Session{ID: in.SessionID, Tool: name}, in.ToolName, []string{filePath}, attrs)
	return nil
}

func grokHookToolFailed(raw json.RawMessage) bool {
	if untypedError(raw) != "" {
		return true
	}
	var resp struct {
		Type    string `json:"type"`
		Status  string `json:"status"`
		IsError bool   `json:"is_error"`
		Success *bool  `json:"success"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return false
	}
	if resp.IsError || resp.Error != "" || strings.EqualFold(resp.Type, "error") {
		return true
	}
	if resp.Success != nil && !*resp.Success {
		return true
	}
	switch strings.ToLower(resp.Status) {
	case "error", "failed", "rejected", "denied", "cancelled", "canceled":
		return true
	}
	return false
}

func extractGrokLiveToolSkill(in *grokHookInput, filePath string) string {
	if len(in.ToolInput) > 0 {
		var raw any
		if json.Unmarshal(in.ToolInput, &raw) == nil {
			if sk, ok := contexttelemetry.ExtractToolSkill(in.ToolName, raw); ok {
				return sk
			}
		}
	}
	if contexttelemetry.IsFileReadTool(in.ToolName) {
		return contexttelemetry.ExtractSkillFromPath(filePath)
	}
	return ""
}

func editsApplied(raw json.RawMessage) bool {
	var result struct {
		Type         string          `json:"type"`
		EditsApplied json.RawMessage `json:"EditsApplied"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Type != "SearchReplace" {
		return false
	}
	applied := bytes.TrimSpace(result.EditsApplied)
	return len(applied) > 0 && applied[0] == '{'
}
