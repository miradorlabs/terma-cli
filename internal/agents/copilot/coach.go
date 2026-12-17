package copilot

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md or .github/copilot-instructions.md"}

func openCoach(env hookrun.Env, in *hookInput) (coach.Session, bool) {
	return coach.Open(env.StateDir, env.Getenv, name, in.SessionID, env.Time())
}

func coachStart(env hookrun.Env, in *hookInput) {
	if s, ok := openCoach(env, in); ok {
		if text := s.Start(coachProfile); text != "" {
			_ = printContext(env, text)
		}
	}
}

func coachPrompt(env hookrun.Env, in *hookInput) string {
	if s, ok := openCoach(env, in); ok {
		return s.Prompt(coachProfile, in.Prompt)
	}
	return ""
}

func coachObserve(env hookrun.Env, in *hookInput) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolName == "" {
		return
	}
	failed := in.ToolResult.ResultType != "" && in.ToolResult.ResultType != "success"
	s.Observe(coach.Call{Tool: in.ToolName, Shape: coach.InputShape(in.ToolInput), Input: string(in.ToolInput), Failed: failed, Edit: editTools[in.ToolName]})
}
