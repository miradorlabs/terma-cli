package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

type claudeHookInput struct {
	SessionID           string          `json:"session_id"`
	TranscriptPath      string          `json:"transcript_path"`
	AgentTranscriptPath string          `json:"agent_transcript_path"`
	Cwd                 string          `json:"cwd"`
	Event               string          `json:"hook_event_name"`
	Error               string          `json:"error"`
	Source              string          `json:"source"`
	Model               string          `json:"model"`
	PromptID            string          `json:"prompt_id"`
	Prompt              string          `json:"prompt"`
	AgentID             string          `json:"agent_id"`
	AgentType           string          `json:"agent_type"`
	ToolName            string          `json:"tool_name"`
	ToolUseID           string          `json:"tool_use_id"`
	ToolInput           claudeToolInput `json:"tool_input"`
	ToolResponse        json.RawMessage `json:"tool_response"`
	StopHookActive      bool            `json:"stop_hook_active"`
	IsInterrupt         bool            `json:"is_interrupt"`
	Reason              string          `json:"reason"`
	ToolCalls           []struct {
		ToolName  string          `json:"tool_name"`
		ToolUseID string          `json:"tool_use_id"`
		ToolInput json.RawMessage `json:"tool_input"`
	} `json:"tool_calls"`
	LastAssistantMessage string `json:"last_assistant_message"`
}

type claudeToolInput struct {
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
	Edits        []struct {
		FilePath string `json:"file_path"`
	} `json:"edits"`
	SubagentType string          `json:"subagent_type"`
	Raw          json.RawMessage `json:"-"`
}

func (t *claudeToolInput) UnmarshalJSON(data []byte) error {
	type plain claudeToolInput
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*t = claudeToolInput(p)
	t.Raw = append(json.RawMessage(nil), data...)
	return nil
}

func readClaudeInput(r io.Reader) (*claudeHookInput, error) {
	in, err := hookrun.ReadInput[claudeHookInput](r)
	if err != nil {
		return nil, err
	}
	if in.SessionID == "" {
		return nil, errors.New("hook input has no session_id")
	}
	return in, nil
}

const claudeTool = "claude-code"

func sessionStart(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if err := coachStart(env, in); err != nil {
		env.Logf("coach: %v", err)
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	env.Announce(r, env.NewSession(r, in.SessionID, claudeTool, in.Model), nil)
	pruneClaudeSubagents(env)
	captureClaudeAccount(env, r, in)
	return nil
}

func sessionEnd(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	limitFromTranscript(env, r, in)
	captureClaudeCallResponses(env, r, in.SessionID, in.TranscriptPath)
	env.EndSession(r, in.SessionID, claudeTool)
	captureClaudeTitle(ctx, env, r, in)
	return nil
}

func stop(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if err := coachStop(env, in); err != nil {
		env.Logf("coach: %v", err)
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	captureClaudeAccount(env, r, in)
	captureClaudeTitle(ctx, env, r, in)
	captureClaudeCallResponses(env, r, in.SessionID, in.TranscriptPath)
	return nil
}

func preToolUse(context.Context, hookrun.Env) error { return nil }

func postToolUse(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !session.ValidID(in.SessionID) {
		return nil
	}
	if !session.ValidID(in.AgentID) {
		if err := coachAfterTool(env, in); err != nil {
			env.Logf("coach: %v", err)
		}
	}
	if claudeReadTools[in.ToolName] {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	sess := session.Session{ID: in.SessionID, Tool: claudeTool, Model: in.Model}
	attrs := hookrun.AgentAttrs(map[string]any{}, in.AgentID, in.AgentType)
	if session.ValidID(in.AgentID) {
		attrs[semconv.TermaAgentIsSubagentKey] = true
		attrs[semconv.TermaAgentTypeKey] = hookrun.SubagentType(in.AgentType)
	}
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	if isClaudeAgentTool(in.ToolName) {
		claudeSubagentCall(env, r, in)
		return nil
	}
	hookrun.BoundedAttr(attrs, semconv.GenAIToolCallIDKey, in.ToolUseID)
	env.Touch(r, sess, in.ToolName, editedPaths(in), attrs)
	return nil
}

var claudeReadTools = map[string]bool{"Read": true, "Grep": true, "Glob": true, "NotebookRead": true, "LS": true, "Bash": true}

func editedPaths(in *claudeHookInput) []string {
	out := []string{in.ToolInput.FilePath, in.ToolInput.NotebookPath}
	for _, e := range in.ToolInput.Edits {
		out = append(out, e.FilePath)
	}
	return out
}
