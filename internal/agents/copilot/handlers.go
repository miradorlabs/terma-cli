package copilot

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/applypatch"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type hookInput struct {
	SessionID      string          `json:"session_id"`
	Cwd            string          `json:"cwd"`
	Prompt         string          `json:"prompt"`
	ToolName       string          `json:"tool_name"`
	ToolUseID      string          `json:"tool_use_id"`
	ToolCallID     string          `json:"tool_call_id"`
	ToolInput      json.RawMessage `json:"tool_input"`
	TranscriptPath string          `json:"transcript_path"`
	TranscriptAlt  string          `json:"transcriptPath"`
	StopHookActive bool            `json:"stop_hook_active"`
	ToolResult     struct {
		ResultType string `json:"result_type"`
		Text       string `json:"text_result_for_llm"`
	} `json:"tool_result"`
}

func (in *hookInput) transcript() string { return cmp.Or(in.TranscriptPath, in.TranscriptAlt) }

var editTools = map[string]bool{
	"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
	"apply_patch": true, "create_file": true, "replace_string_in_file": true, "multi_replace_string_in_file": true,
	"insert_edit_into_file": true, "edit_notebook_file": true,
}

func readInput(env hookrun.Env) (*hookInput, bool) {
	in, err := hookrun.ReadInput[hookInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil, false
	}
	if !session.ValidID(in.SessionID) {
		env.Logf("ignoring a missing or unsafe session id")
		return nil, false
	}
	return in, true
}

func sessionStart(ctx context.Context, env hookrun.Env) error {
	in, ok := readInput(env)
	if !ok {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coachStart(ctx, env, in)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	env.Announce(r, env.NewSession(r, in.SessionID, name, ""), nil)
	return nil
}

func prompt(ctx context.Context, env hookrun.Env) error {
	in, ok := readInput(env)
	if !ok {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		return commandNote(env, msg)
	}
	promptSkills(ctx, env, in)
	return showNotifications(ctx, env, in)
}

func promptSkills(ctx context.Context, env hookrun.Env, in *hookInput) {
	skills := contexttelemetry.ExtractPromptSkills(in.Prompt)
	if len(skills) == 0 {
		return
	}
	r, err := env.Repo(ctx)
	if err != nil {
		return
	}
	for _, skill := range skills {
		attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
			SessionID:      in.SessionID,
			MainAgent:      name,
			EvidenceSource: "copilot_hook",
			HookEvent:      "userPromptSubmitted",
			SkillName:      skill,
			SkillSource:    semconv.TermaSkillSourcePrompt,
		})
		env.EmitFor(r, spool.Event{Name: semconv.TermaSkillLoadedEvent, SessionID: in.SessionID, Attrs: attrs})
	}
}

func postToolUse(ctx context.Context, env hookrun.Env) error {
	in, ok := readInput(env)
	if !ok {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coachTool(ctx, env, in, "PostToolUse")
	if in.ToolResult.ResultType != "" && in.ToolResult.ResultType != "success" {
		return nil
	}
	if skill, ok := contexttelemetry.ExtractToolSkill(in.ToolName, string(in.ToolInput)); ok {
		if r, err := env.Repo(ctx); err == nil {
			attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
				SessionID:      in.SessionID,
				MainAgent:      name,
				EvidenceSource: "copilot_hook",
				HookEvent:      "postToolUse",
				SkillName:      skill,
				SkillSource:    semconv.TermaSkillSourceTool,
				ToolName:       in.ToolName,
			})
			env.EmitFor(r, spool.Event{Name: semconv.TermaSkillLoadedEvent, SessionID: in.SessionID, Attrs: attrs})
		}
	}
	if !editTools[in.ToolName] {
		return nil
	}
	paths := editedPaths(in.ToolInput)
	if len(paths) == 0 {
		return nil
	}
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	env.Touch(r, session.Session{ID: in.SessionID, Tool: name}, in.ToolName, paths, nil)
	return nil
}

func editedPaths(raw json.RawMessage) []string {
	var patch string
	if json.Unmarshal(raw, &patch) == nil {
		return applypatch.Paths(patch)
	}
	var input struct {
		Path         string `json:"path"`
		FilePath     string `json:"file_path"`
		FilePathVS   string `json:"filePath"`
		NotebookPath string `json:"notebook_path"`
		Input        string `json:"input"`
		Replacements []struct {
			FilePath string `json:"filePath"`
		} `json:"replacements"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return nil
	}
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	add(cmp.Or(input.Path, input.FilePath, input.FilePathVS, input.NotebookPath))
	for _, r := range input.Replacements {
		add(r.FilePath)
	}
	for _, p := range applypatch.Paths(input.Input) {
		add(p)
	}
	return out
}

func postToolUseFailure(ctx context.Context, env hookrun.Env) error {
	if in, ok := readInput(env); ok {
		env.Cwd = cmp.Or(in.Cwd, env.Cwd)
		coachTool(ctx, env, in, "PostToolUseFailure")
	}
	return nil
}

func stop(ctx context.Context, env hookrun.Env) error {
	in, ok := readInput(env)
	if !ok {
		return nil
	}
	coachStop(env, in)
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	captureTitle(ctx, env, r, in.SessionID)
	return nil
}

func sessionEnd(ctx context.Context, env hookrun.Env) error {
	in, ok := readInput(env)
	if !ok {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	captureTitle(ctx, env, r, in.SessionID)
	env.EndSession(r, in.SessionID, name)
	return nil
}
