package grok

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

func coachTake(env hookrun.Env, in *grokHookInput) string {
	if in.child() {
		return ""
	}
	if s, ok := env.OpenCoach(name, in.SessionID); ok {
		return s.Take(coachProfile)
	}
	return ""
}
