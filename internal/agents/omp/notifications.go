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
	if s, ok := coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, coachProfile.Harness, in.SessionID, env.Time()); ok {
		coached = s.Prompt(coachProfile, "")
	}
	note := ""
	if d, ok := env.TakeNotifications(ctx, Agent{}.SourceSystem(), in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("ask")), d)
	}
	text := coach.Join(coached, note)
	if text == "" {
		return nil
	}
	_, err = io.WriteString(env.Stdout, text)
	return err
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
