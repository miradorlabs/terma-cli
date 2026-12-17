package grok

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

var coachEditTools = map[string]bool{"search_replace": true, "write": true}

func openCoach(env hookrun.Env, in *grokHookInput) (coach.Session, bool) {
	if in.child() {
		return coach.Session{}, false
	}
	return coach.Open(env.StateDir, env.Getenv, name, in.SessionID, env.Time())
}

func coachTurn(env hookrun.Env, in *grokHookInput) {
	if s, ok := openCoach(env, in); ok && in.SubagentID == "" {
		s.Turn(in.Prompt)
	}
}

func coachAfterTool(env hookrun.Env, in *grokHookInput) string {
	s, ok := openCoach(env, in)
	if !ok {
		return ""
	}
	if in.ToolName != "" {
		s.Observe(coach.CallFrom(in.ToolName, in.ToolInput, in.ToolResponse, coachEditTools[in.ToolName]))
	}
	return s.Take(coachProfile)
}
