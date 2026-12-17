package antigravity

import (
	"strings"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: antigravityTool, RulesFile: "the project's AGENTS.md or GEMINI.md"}

func openCoach(env hookrun.Env, in *antigravityHookInput) (coach.Session, bool) {
	return coach.Open(env.StateDir, env.Getenv, antigravityTool, in.id(), env.Time())
}

func coachInvocation(env hookrun.Env, in *antigravityHookInput, userTurn bool) string {
	s, ok := openCoach(env, in)
	if !ok {
		return ""
	}
	if userTurn {
		return s.Prompt(coachProfile, in.LastUserInput)
	}
	return s.Take(coachProfile)
}

func coachObserve(env hookrun.Env, in *antigravityHookInput) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolCall == nil || in.ToolCall.Name == "" {
		return
	}
	name := in.ToolCall.Name
	edit := strings.Contains(strings.ToLower(name), "edit") || strings.Contains(strings.ToLower(name), "write")
	shape := coach.InputShapeWith(in.ToolCall.Args, []string{"CommandLine", "command"}, []string{"TargetFile", "AbsolutePath", "path"})
	s.Observe(coach.Call{Tool: name, Shape: shape, Input: string(in.ToolCall.Args), Failed: strings.TrimSpace(in.Error) != "", Edit: edit})
}
