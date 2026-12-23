package antigravity

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: antigravityTool, RulesFile: "the project's AGENTS.md or GEMINI.md"}

func openCoach(env hookrun.Env, in *antigravityHookInput) coach.Session {
	s, _ := env.OpenCoach(antigravityTool, in.id())
	return s
}

func coachTake(env hookrun.Env, in *antigravityHookInput, note string) error {
	return openCoach(env, in).Take(coachProfile, func(guide string) error { return antigravityRespond(env, coach.Join(guide, note)) })
}
