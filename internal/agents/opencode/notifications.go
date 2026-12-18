package opencode

import (
	"cmp"
	"context"
	"io"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

const eventNotify = "opencode-notify"

type notifyInput struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Prompt    string `json:"prompt"`
}

func notify(ctx context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[notifyInput](env.Stdin)
	if err != nil || in.SessionID == "" {
		return nil
	}
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		recordCoachCommand(env, in.SessionID, in.Prompt)
		if env.Stdout == nil {
			return nil
		}
		_, err = io.WriteString(env.Stdout, notifications.CommandNote(msg))
		return err
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coached := ""
	if s, ok := coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, name, in.SessionID, env.Time()); ok {
		coached = s.Prompt(coachProfile, in.Prompt)
	}
	note := ""
	if d, ok := env.TakeNotifications(ctx, name, in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("question")), d)
	}
	text := coach.Join(coached, note)
	if text == "" || env.Stdout == nil {
		return nil
	}
	_, err = io.WriteString(env.Stdout, text)
	return err
}
