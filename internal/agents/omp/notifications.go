package omp

import (
	"cmp"
	"context"
	"io"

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
	d, ok := env.TakeNotifications(ctx, Agent{}.SourceSystem(), in.SessionID)
	if !ok {
		return nil
	}
	_, err = io.WriteString(env.Stdout, notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("ask")), d))
	return err
}

type ompCommandInput struct {
	Text string `json:"text"`
}

func promptCommand(_ context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[ompCommandInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	msg, ok := env.NotificationCommand(in.Text)
	if !ok || env.Stdout == nil {
		return nil
	}
	_, err = io.WriteString(env.Stdout, msg)
	return err
}
