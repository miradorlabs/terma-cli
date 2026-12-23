package omp

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const eventCoachTool = "omp-tool"

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

func openCoach(env hookrun.Env, sessionID string) coach.Session {
	s, _ := env.OpenCoach(name, sessionID)
	return s
}

func coachTake(env hookrun.Env, in *ompPromptHookInput, note string) error {
	return openCoach(env, in.SessionID).Take(coachProfile, func(guide string) error { return env.WriteCoach(coach.Join(guide, note)) })
}

func coachTool(_ context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[ompPromptHookInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	return coachTake(env, in, "")
}
