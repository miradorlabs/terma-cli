package claude

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's CLAUDE.md or AGENTS.md"}

func openCoach(env hookrun.Env, in *claudeHookInput) coach.Session {
	s, ok := env.OpenCoach(name, in.SessionID)
	if !ok || in.AgentID != "" || headlessRun(env.Getenv) {
		return coach.Session{}
	}
	return s
}

func coachStart(env hookrun.Env, in *claudeHookInput) error {
	return openCoach(env, in).Start(coachProfile, func(guide string) error { return emitContext(env, "SessionStart", guide) })
}

func coachTake(env hookrun.Env, in *claudeHookInput, event, note string) error {
	return openCoach(env, in).Take(coachProfile, func(guide string) error { return emitContext(env, event, coach.Join(guide, note)) })
}

func emitContext(env hookrun.Env, event, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(promptOutput{HookSpecificOutput: promptContext{HookEventName: event, AdditionalContext: text}})
}
