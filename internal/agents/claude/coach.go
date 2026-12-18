package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/session"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's CLAUDE.md or AGENTS.md"}

func openCoach(env hookrun.Env, in *claudeHookInput) (coach.Session, bool) {
	if headlessRun(env.Getenv) {
		return coach.Session{}, false
	}
	return coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, name, in.SessionID, env.Time())
}

func coachObserve(s coach.Session, in *claudeHookInput) {
	if scan := coachScanner(in); scan != nil {
		s.ObserveScan(scan)
	}
}

func coachScanner(in *claudeHookInput) func(int64) (int64, []coach.Call) {
	if in.TranscriptPath == "" {
		return nil
	}
	return func(offset int64) (int64, []coach.Call) { return scanCoachTranscript(in.TranscriptPath, offset) }
}

func liveCall(tool, id string, input, response json.RawMessage) coach.Call {
	c := coach.CallFrom(tool, input, response, coachEditTools[tool])
	c.ID = id
	if c.Edit {
		c.Result = coach.FileDigest(c.Shape)
	}
	return c
}

func coachStart(ctx context.Context, env hookrun.Env, in *claudeHookInput) error {
	s, ok := openCoach(env, in)
	if !ok || env.Stdout == nil {
		return nil
	}
	if in.Source == "compact" {
		return emitCoach(ctx, env, in, "SessionStart", s, s.Resume(coachProfile))
	}
	return emitCoach(ctx, env, in, "SessionStart", s, s.Start(coachProfile))
}

func coachPrompt(env hookrun.Env, in *claudeHookInput) (string, coach.Session) {
	s, ok := openCoach(env, in)
	if !ok {
		return "", s
	}
	coachObserve(s, in)
	text := s.Prompt(coachProfile, repeatablePrompt(in.Prompt))
	return text, s
}

var pastedBlock = regexp.MustCompile(`(?s)<pasted_content\b[^>]*>.*?</pasted_content>`)

func repeatablePrompt(prompt string) string {
	if strings.Contains(prompt, "<cross-session-message") || strings.Contains(prompt, "<teammate-message") {
		return ""
	}
	return pastedBlock.ReplaceAllString(prompt, " ")
}

func coachAfterTool(ctx context.Context, env hookrun.Env, in *claudeHookInput) error {
	s, ok := openCoach(env, in)
	if !ok || env.Stdout == nil {
		return nil
	}
	var calls []coach.Call
	if in.ToolName != "" && len(in.ToolInput.Raw) > 0 {
		calls = append(calls, liveCall(in.ToolName, in.ToolUseID, in.ToolInput.Raw, in.ToolResponse))
	}
	return emitCoach(ctx, env, in, "PostToolUse", s, s.Tool(coachProfile, coachScanner(in), calls, false))
}

func coachStop(env hookrun.Env, in *claudeHookInput) {
	if session.ValidID(in.AgentID) || env.Stdout == nil {
		return
	}
	s, ok := openCoach(env, in)
	if !ok {
		return
	}
	var scan coach.UsageScan
	if in.TranscriptPath != "" {
		scan = func(offset int64, last string, since time.Time) (int64, string, coach.Usage) {
			return scanCoachUsage(in.TranscriptPath, offset, last, since)
		}
	}
	s.Stop(in.LastAssistantMessage, in.StopHookActive, scan)
}

func coachAfterFailure(ctx context.Context, env hookrun.Env, in *claudeHookInput) error {
	if in.IsInterrupt || session.ValidID(in.AgentID) {
		return nil
	}
	s, ok := openCoach(env, in)
	if !ok || env.Stdout == nil {
		return nil
	}
	var calls []coach.Call
	if in.ToolName != "" {
		c := coach.CallFrom(in.ToolName, in.ToolInput.Raw, nil, coachEditTools[in.ToolName])
		c.ID, c.Failed, c.Error = in.ToolUseID, true, in.Error
		calls = append(calls, c)
	}
	return emitCoach(ctx, env, in, "PostToolUseFailure", s, s.Tool(coachProfile, coachScanner(in), calls, false))
}

func postToolUseFailure(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !session.ValidID(in.SessionID) {
		return nil
	}
	if err := coachAfterFailure(ctx, env, in); err != nil {
		env.Logf("coach: %v", err)
	}
	return nil
}

func postToolBatch(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !session.ValidID(in.SessionID) || session.ValidID(in.AgentID) || env.Stdout == nil {
		return nil
	}
	s, ok := openCoach(env, in)
	if !ok {
		return nil
	}
	calls := make([]coach.Call, 0, len(in.ToolCalls))
	for _, tc := range in.ToolCalls {
		if tc.ToolName != "" {
			calls = append(calls, liveCall(tc.ToolName, tc.ToolUseID, tc.ToolInput, nil))
		}
	}
	if err := emitCoach(ctx, env, in, "PostToolBatch", s, s.Tool(coachProfile, coachScanner(in), calls, true)); err != nil {
		env.Logf("coach: %v", err)
	}
	return nil
}

func interrupt(_ context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if in.Source != "user" || in.Reason == "rewind" || !session.ValidID(in.SessionID) || session.ValidID(in.AgentID) {
		return nil
	}
	if s, ok := openCoach(env, in); ok {
		s.Interrupted()
	}
	return nil
}

func recordCoachCommand(env hookrun.Env, in *claudeHookInput) {
	if c, ok := notifications.ParseCommand(in.Prompt); ok {
		coach.RecordCommand(env.StateDir, name, in.SessionID, c.Verb, env.Time())
	}
}

type coachOutput struct {
	HookSpecificOutput promptContext `json:"hookSpecificOutput"`
	SystemMessage      string        `json:"systemMessage,omitempty"`
}

func emitCoach(ctx context.Context, env hookrun.Env, in *claudeHookInput, event string, s coach.Session, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	out := coachOutput{promptContext{HookEventName: event, AdditionalContext: text}, s.Notice()}
	if err := json.NewEncoder(env.Stdout).Encode(out); err != nil {
		return err
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	env.EmitNudges(ctx, claudeTool, in.SessionID, event, in.PromptID, s.Nudges())
	return nil
}
