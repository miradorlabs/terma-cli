package pi

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

type coachInput struct {
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
}

const (
	eventCoachPrompt  = name + "-coach-prompt"
	eventCoachCompact = name + "-coach-compact"
	eventCommand      = name + "-command"
)

func coachEvents() map[string]agents.Handler {
	return map[string]agents.Handler{
		eventCoachPrompt:  coachPrompt,
		eventCoachCompact: coachCompact,
		eventCommand:      coachCommand,
	}
}

func readCoach(env hookrun.Env) (*coachInput, bool) {
	in, err := hookrun.ReadInput[coachInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil, false
	}
	return in, true
}

func openCoach(env hookrun.Env) (coach.Session, bool) {
	in, ok := readCoach(env)
	if !ok {
		return coach.Session{}, false
	}
	return env.OpenCoach(name, in.SessionID)
}

func coachPrompt(_ context.Context, env hookrun.Env) error {
	s, ok := openCoach(env)
	if !ok {
		return nil
	}
	return env.WriteCoach(s.Take(coachProfile))
}

func coachCompact(_ context.Context, env hookrun.Env) error {
	if s, ok := openCoach(env); ok {
		s.Compacted()
	}
	return nil
}

func coachCommand(_ context.Context, env hookrun.Env) error {
	in, ok := readCoach(env)
	if !ok {
		return nil
	}
	msg, ok := env.NotificationCommand(in.Text)
	if !ok {
		return nil
	}
	return env.WriteCoach(msg)
}
