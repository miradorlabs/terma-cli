package omp

import (
	"cmp"
	"context"
	"io"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

type ompPromptHookInput struct {
	Prompt    string `json:"prompt"`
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
	s, ok := coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, coachProfile.Harness, in.SessionID, env.Time())
	if ok {
		coached = s.Prompt(coachProfile, in.Prompt)
	}
	note := ""
	if d, ok := env.TakeNotifications(ctx, Agent{}.SourceSystem(), in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("ask")), d)
	}
	return env.WriteCoach(ctx, eventNotify, "", s, coach.Join(coached, note))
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
	recordCoachCommand(env, in.SessionID, in.Text)
	if env.Stdout == nil {
		return nil
	}
	_, err = io.WriteString(env.Stdout, msg)
	return err
}
