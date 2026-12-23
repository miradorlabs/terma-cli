package opencode

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

const (
	eventCoachTool    = "opencode-tool"
	eventCoachCompact = "opencode-compact"
)

type coachInput struct {
	SessionID   string `json:"session_id"`
	Cwd         string `json:"cwd"`
	Parent      string `json:"parent_session_id"`
	Prompt      string `json:"prompt"`
	ObserveOnly bool   `json:"observe_only"`
}

func openCoach(env hookrun.Env, in *coachInput) coach.Session {
	s, ok := env.OpenCoach(name, in.SessionID)
	if !ok || in.Parent != "" || coach.Headless(env.Getenv, runCommand) {
		return coach.Session{}
	}
	return s
}

func coachTake(env hookrun.Env, in *coachInput, note string) error {
	return openCoach(env, in).Take(coachProfile, func(guide string) error { return env.WriteCoach(coach.Join(guide, note)) })
}

func readCoachInput(env hookrun.Env) (*coachInput, bool) {
	in, err := hookrun.ReadInput[coachInput](env.Stdin)
	if err != nil || in.SessionID == "" {
		return nil, false
	}
	return in, true
}

func coachTool(_ context.Context, env hookrun.Env) error {
	in, ok := readCoachInput(env)
	if !ok {
		return nil
	}
	return coachTake(env, in, "")
}

func coachCompact(_ context.Context, env hookrun.Env) error {
	if in, ok := readCoachInput(env); ok {
		openCoach(env, in).Compacted()
	}
	return nil
}
