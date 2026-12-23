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
	s, ok := env.OpenCoach(name, in.SessionID)
	if !ok || coach.Headless(env.Getenv, execRun) {
		return coach.Session{}, false
	}
	return s, true
}

func coachStart(env hookrun.Env, in *codexHookInput) error {
	s, ok := openCoach(env, in)
	if !ok {
		return nil
	}
	return emitContext(env, "SessionStart", s.Start(coachProfile))
}

func coachTake(env hookrun.Env, in *codexHookInput) string {
	s, ok := openCoach(env, in)
	if !ok {
		return ""
	}
	return s.Take(coachProfile)
}

func emitContext(env hookrun.Env, event, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(promptOutput{HookSpecificOutput: promptContext{HookEventName: event, AdditionalContext: text}})
}
