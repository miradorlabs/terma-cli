package omp

import (
	"cmp"
	"context"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

const eventNotify = "omp-notify"

type ompPromptHookInput struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
}

func promptNotifications(ctx context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[ompPromptHookInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if in.SessionID == "" || env.Stdout == nil {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coached := ""
	if s, ok := env.OpenCoach(name, in.SessionID); ok {
		coached = s.Take(coachProfile)
	}
	note := ""
	if d, ok := env.TakeNotifications(ctx, Agent{}.SourceSystem(), in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("ask")), d)
	}
	return env.WriteCoach(coach.Join(coached, note))
}

type ompCommandInput struct {
	Text      string `json:"text"`
	SessionID string `json:"session_id"`
}

func promptCommand(_ context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[ompCommandInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	msg, ok := env.NotificationCommand(in.Text)
	if !ok {
		return nil
	}
	return env.WriteCoach(msg)
}
