package claude

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's CLAUDE.md or AGENTS.md"}

func openCoach(env hookrun.Env, in *claudeHookInput) (coach.Session, bool) {
	s, ok := env.OpenCoach(name, in.SessionID)
	if !ok || headlessRun(env.Getenv) {
		return coach.Session{}, false
	}
	return s, true
}

func coachStart(env hookrun.Env, in *claudeHookInput) error {
	if env.Stdout == nil {
		return nil
	}
	s, ok := openCoach(env, in)
	if !ok {
		return nil
	}
	return emitContext(env, "SessionStart", s.Start(coachProfile))
}

func coachTake(env hookrun.Env, in *claudeHookInput) string {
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
