package antigravity

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: antigravityTool, RulesFile: "the project's AGENTS.md or GEMINI.md"}

func coachTake(env hookrun.Env, in *antigravityHookInput) string {
	if s, ok := env.OpenCoach(antigravityTool, in.id()); ok {
		return s.Take(coachProfile)
	}
	return ""
}

func coachCompacted(env hookrun.Env, in *antigravityHookInput) {
	if s, ok := env.OpenCoach(antigravityTool, in.id()); ok {
		s.Compacted()
	}
}
