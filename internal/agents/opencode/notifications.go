package opencode

import (
	"cmp"
	"context"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

const eventNotify = "opencode-notify"

func notify(ctx context.Context, env hookrun.Env) error {
	in, ok := readCoachInput(env)
	if !ok {
		return nil
	}
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		if in.ObserveOnly {
			return nil
		}
		return env.WriteCoach(notifications.CommandNote(msg))
	}
	if in.ObserveOnly || env.Stdout == nil {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coached := ""
	if s, ok := openCoach(env, in); ok {
		coached = s.Take(coachProfile)
	}
	note := ""
	if d, ok := env.TakeNotifications(ctx, name, in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("question")), d)
	}
	return env.WriteCoach(coach.Join(coached, note))
}
