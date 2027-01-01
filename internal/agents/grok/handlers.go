package grok

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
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
	return checkInput(hookrun.ReadInput[grokHookInput](r))
}

func readToolInput(r io.Reader) (*grokHookInput, error) {
	return checkInput(hookrun.ReadToolInput[grokHookInput](r, "file_path", "path", "type", "EditsApplied",
		"subagent_id", "subagent_type", "duration_ms", "text", "Result", "task_id", "status", "exit_code", "duration_secs", "outcome"))
}

func checkInput(in *grokHookInput, err error) (*grokHookInput, error) {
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
	captureLiveSkills(env, r, in)
	env.EndSession(r, in.SessionID, name)
	return nil
}

func stop(ctx context.Context, env hookrun.Env) error {
	in, err := readInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !titled(in) && updatesPath(in) == "" {
		return nil
	}
	if r, ok := env.Open(ctx, in.SessionID, in.Cwd); ok {
		captureTitle(env, r, in)
		captureLiveSkills(env, r, in)
	}
	return nil
}

func postToolUse(ctx context.Context, env hookrun.Env) error {
	in, err := readToolInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	postToolTelemetry(ctx, env, in)
	return deliverNotifications(ctx, env, in)
}

func postToolTelemetry(ctx context.Context, env hookrun.Env, in *grokHookInput) {
	switch in.ToolName {
	case toolSpawnSubagent, toolTaskOutput, toolKillTask:
		subagentTool(ctx, env, in)
		return
	}
	if !session.ValidID(in.SessionID) {
		return
	}
	filePath := in.toolFilePath()
	if filePath == "" || !editsApplied(in.ToolResponse) {
		return
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return
	}
	attrs := map[string]any{}
	if in.child() {
		attrs = hookrun.AgentAttrs(attrs, in.SessionID, in.SubagentType)
		attrs[semconv.TermaAgentIsSubagentKey] = true
		attrs[semconv.TermaAgentTypeKey] = hookrun.SubagentType(in.SubagentType)
	}
	hookrun.BoundedAttr(attrs, semconv.GenAIToolCallIDKey, in.ToolUseID)
	env.Touch(r, session.Session{ID: in.SessionID, Tool: name}, in.ToolName, []string{filePath}, attrs)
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
