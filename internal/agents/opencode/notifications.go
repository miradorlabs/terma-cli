package opencode

import (
	"cmp"
	"context"
	"io"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

const eventNotify = "opencode-notify"

type notifyInput struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
}

func notify(ctx context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[notifyInput](env.Stdin)
	if err != nil || in.SessionID == "" {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	d, ok := env.TakeNotifications(ctx, name, in.SessionID)
	if !ok || env.Stdout == nil {
		return nil
	}
	_, err = io.WriteString(env.Stdout, notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("question")), d))
	return err
}
