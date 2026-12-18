package grok

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

var coachEditTools = map[string]bool{"search_replace": true, "write": true}

func openCoach(env hookrun.Env, in *grokHookInput) (coach.Session, bool) {
	if in.child() {
		return coach.Session{}, false
	}
	return coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, name, in.SessionID, env.Time())
}

func coachTurn(env hookrun.Env, in *grokHookInput) {
	if s, ok := openCoach(env, in); ok && in.SubagentID == "" {
		s.Turn(in.Prompt)
	}
}

func coachAfterTool(env hookrun.Env, in *grokHookInput) (string, coach.Session) {
	s, ok := openCoach(env, in)
	if !ok {
		return "", s
	}
	if in.ToolName != "" {
		c := coach.CallFrom(in.ToolName, in.ToolInput, in.ToolResponse, coachEditTools[in.ToolName])
		c.ID = in.ToolUseID
		s.Observe(c)
	}
	return s.Take(coachProfile), s
}

func coachStop(env hookrun.Env, in *grokHookInput) error {
	s, ok := openCoach(env, in)
	if !ok || in.SubagentID != "" {
		return nil
	}
	if reason := s.Stop(in.LastAssistantMessage, in.StopHookActive, nil); reason != "" {
		return blockPrompt(env, reason)
	}
	return nil
}

func recordCoachCommand(env hookrun.Env, in *grokHookInput) {
	if c, ok := notifications.ParseCommand(in.Prompt); ok {
		coach.RecordCommand(env.StateDir, name, in.SessionID, c.Verb, env.Time())
	}
}
