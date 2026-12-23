package copilot

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md or .github/copilot-instructions.md"}

func coachStart(env hookrun.Env, in *hookInput) {
	if s, ok := env.OpenCoach(name, in.SessionID); ok {
		_ = printCoach(env, s.Start(coachProfile))
	}
}

func coachTake(env hookrun.Env, in *hookInput) string {
	if s, ok := env.OpenCoach(name, in.SessionID); ok {
		return s.Take(coachProfile)
	}
	return ""
}

func printCoach(env hookrun.Env, text string) error {
	if text == "" {
		return nil
	}
	return printContext(env, text)
}
