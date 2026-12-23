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

func openCoach(env hookrun.Env, in *coachInput) (coach.Session, bool) {
	if in.Parent != "" {
		return coach.Session{}, false
	}
	s, ok := env.OpenCoach(name, in.SessionID)
	if !ok || coach.Headless(env.Getenv, runCommand) {
		return coach.Session{}, false
	}
	return s, true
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
	if !ok || env.Stdout == nil {
		return nil
	}
	if s, ok := openCoach(env, in); ok {
		return env.WriteCoach(s.Take(coachProfile))
	}
	return nil
}

func coachCompact(_ context.Context, env hookrun.Env) error {
	if in, ok := readCoachInput(env); ok {
		if s, ok := openCoach(env, in); ok {
			s.Compacted()
		}
	}
	return nil
}
