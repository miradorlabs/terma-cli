package cursor

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

var coachProfile = coach.Profile{Harness: cursorTool, RulesFile: "the project's AGENTS.md (or a .cursor/rules file)"}

var coachEditTools = map[string]bool{"Write": true, "StrReplace": true, "Edit": true, "MultiEdit": true, "Delete": true, "EditNotebook": true}

type coachOutput struct {
	AdditionalContext string `json:"additional_context"`
}

type stopOutput struct {
	FollowupMessage string `json:"followup_message"`
}

type promptBlock struct {
	Continue    bool   `json:"continue"`
	UserMessage string `json:"user_message"`
}

func openCoach(env hookrun.Env, in *cursorHookInput) (coach.Session, bool) {
	return coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, cursorTool, in.id(), env.Time())
}

func coachStart(ctx context.Context, env hookrun.Env, in *cursorHookInput) {
	s, ok := openCoach(env, in)
	if !ok {
		return
	}
	text := s.Start(coachProfile)
	s.Compacted()
	emitCoach(ctx, env, in, "sessionStart", s, text)
}

func coachCall(in *cursorHookInput, failed bool) coach.Call {
	c := coach.CallFrom(in.ToolName, in.ToolInput, nil, coachEditTools[in.ToolName])
	c.ID, c.Input = in.ToolUseID, string(in.ToolInput)
	c.Failed = failed && strings.TrimSpace(string(in.IsInterrupt)) != "true"
	return c
}

func coachTool(ctx context.Context, env hookrun.Env, in *cursorHookInput, hook string) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolName == "" {
		return
	}
	s.Observe(coachCall(in, hook == "postToolUseFailure"))
	emitCoach(ctx, env, in, hook, s, s.Take(coachProfile))
}

func coachHook(env hookrun.Env, in *cursorHookInput, hook string) {
	s, ok := openCoach(env, in)
	if !ok {
		return
	}
	switch hook {
	case "beforeSubmitPrompt":
		s.Turn(in.Prompt)
	case "afterAgentResponse":
		s.Replied(in.Text)
	case "preCompact":
		s.Compacted()
	case "stop":
		coachStop(env, s, in)
	}
}

func coachStop(env hookrun.Env, s coach.Session, in *cursorHookInput) {
	if in.Status == "aborted" {
		s.Interrupted()
		return
	}
	loops, _, _ := hookrun.JSONNumber(in.LoopCount, true)
	reason := s.Stop("", loops > 0, nil)
	if reason != "" && env.Stdout != nil {
		_ = json.NewEncoder(env.Stdout).Encode(stopOutput{FollowupMessage: reason})
	}
}

func coachCommand(env hookrun.Env, in *cursorHookInput) bool {
	msg, ok := env.NotificationCommand(in.Prompt)
	if !ok {
		return false
	}
	if c, ok := notifications.ParseCommand(in.Prompt); ok {
		coach.RecordCommand(env.StateDir, cursorTool, in.id(), c.Verb, env.Time())
	}
	if env.Stdout != nil {
		_ = json.NewEncoder(env.Stdout).Encode(promptBlock{Continue: false, UserMessage: msg})
	}
	return true
}

func emitCoach(ctx context.Context, env hookrun.Env, in *cursorHookInput, hook string, s coach.Session, text string) {
	if text == "" || env.Stdout == nil {
		return
	}
	if json.NewEncoder(env.Stdout).Encode(coachOutput{AdditionalContext: text}) == nil {
		env.EmitNudges(ctx, cursorTool, s.ID, hook, in.GenerationID, s.Nudges())
	}
}
