package cursor

import (
	"context"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: cursorTool, RulesFile: "the project's AGENTS.md (or a .cursor/rules file)"}

var coachEditTools = map[string]bool{"Write": true, "StrReplace": true, "Edit": true, "MultiEdit": true, "Delete": true, "EditNotebook": true}

type coachOutput struct {
	AdditionalContext string `json:"additional_context"`
}

type promptBlock struct {
	Continue    bool   `json:"continue"`
	UserMessage string `json:"user_message"`
}

func openCoach(env hookrun.Env, in *cursorHookInput) (coach.Session, bool) {
	return env.OpenCoach(cursorTool, in.id(), in.cwd(env.Cwd))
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

func coachCall(in *cursorHookInput, failed bool, cwd string) coach.Call {
	c := coach.CallFrom(in.ToolName, in.ToolInput, nil, coachEditTools[in.ToolName])
	c.ID, c.Input = in.ToolUseID, string(in.ToolInput)
	interrupted, _ := cursorBool(in.IsInterrupt)
	c.Failed, c.NotRun = failed, interrupted || failed && in.FailureType == "permission_denied"
	if c.Failed {
		c.Error = in.ErrorMessage
	}
	if c.Edit && !failed && !c.NotRun && c.Shape != "" {
		c.EditedFile(c.Shape, cwd)
	}
	return c
}

func coachTool(ctx context.Context, env hookrun.Env, in *cursorHookInput, hook string) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolName == "" {
		return
	}
	s.Observe(coachCall(in, hook == "postToolUseFailure", in.cwd(env.Cwd)))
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
	s.Stop("", loops > 0)
}

func coachCommand(env hookrun.Env, in *cursorHookInput) bool {
	msg, ok := env.NotificationCommand(in.Prompt)
	if !ok {
		return false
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
