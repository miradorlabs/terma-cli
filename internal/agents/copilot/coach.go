package copilot

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md or .github/copilot-instructions.md"}

func openCoach(env hookrun.Env, in *hookInput) coach.Session {
	s, ok := env.OpenCoach(name, in.SessionID)
	if !ok || in.AgentID != "" {
		return coach.Session{}
	}
	return s
}

func coachStart(env hookrun.Env, in *hookInput) error {
	return openCoach(env, in).Start(coachProfile, func(guide string) error { return printCoach(env, guide) })
}

func coachTake(env hookrun.Env, in *hookInput, note string) error {
	return openCoach(env, in).Take(coachProfile, func(guide string) error { return printCoach(env, coach.Join(guide, note)) })
}

func printCoach(env hookrun.Env, text string) error {
	if text == "" {
		return nil
	}
	return printContext(env, text)
}
