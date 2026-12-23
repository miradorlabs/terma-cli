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
	eventCoachTool    = name + "-coach-tool"
	eventCoachCompact = name + "-coach-compact"
	eventCommand      = name + "-command"
)

func coachEvents() map[string]agents.Handler {
	return map[string]agents.Handler{
		eventCoachPrompt:  coachTake,
		eventCoachTool:    coachTake,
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

func openCoach(env hookrun.Env) coach.Session {
	in, ok := readCoach(env)
	if !ok {
		return coach.Session{}
	}
	s, _ := env.OpenCoach(name, in.SessionID)
	return s
}

func coachTake(_ context.Context, env hookrun.Env) error {
	return openCoach(env).Take(coachProfile, env.WriteCoach)
}

func coachCompact(_ context.Context, env hookrun.Env) error {
	openCoach(env).Compacted()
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
