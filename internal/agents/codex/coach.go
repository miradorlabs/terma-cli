package codex

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

func openCoach(env hookrun.Env, in *codexHookInput) (coach.Session, bool) {
	if session.ValidID(in.AgentID) {
		return coach.Session{}, false
	}
	return coach.Open(env.StateDir, env.Getenv, name, in.SessionID, env.Time())
}

func coachStart(env hookrun.Env, in *codexHookInput) error {
	s, ok := openCoach(env, in)
	if !ok {
		return nil
	}
	return emitCoach(env, "SessionStart", s.Start(coachProfile))
}

func coachPrompt(env hookrun.Env, in *codexHookInput) string {
	s, ok := openCoach(env, in)
	if !ok {
		return ""
	}
	return s.Prompt(coachProfile, in.Prompt)
}

func coachObserve(env hookrun.Env, in *codexHookInput) {
	if s, ok := openCoach(env, in); ok && in.ToolName != "" {
		s.Observe(coach.CallFrom(in.ToolName, in.ToolInput, in.ToolResponse, in.ToolName == codexPatchTool))
	}
}

func emitCoach(env hookrun.Env, event, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(promptOutput{promptContext{HookEventName: event, AdditionalContext: text}})
}
