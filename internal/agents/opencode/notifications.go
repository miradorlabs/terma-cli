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

func notify(ctx context.Context, env hookrun.Env) error {
	in, ok := readCoachInput(env)
	if !ok {
		return nil
	}
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		if env.Stdout == nil || in.ObserveOnly {
			return nil
		}
		_, err := io.WriteString(env.Stdout, notifications.CommandNote(msg))
		return err
	}
	if in.ObserveOnly {
		if s, ok := openCoach(env, in); ok {
			s.Turn(in.PromptHash)
		}
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coached := ""
	s, ok := openCoach(env, in)
	if ok {
		coached = s.Prompt(coachProfile, cmp.Or(in.Prompt, in.PromptHash))
	}
	note := ""
	if d, ok := env.TakeNotifications(ctx, name, in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("question")), d)
	}
	return env.WriteCoach(ctx, eventNotify, in.TurnID, s, coach.Join(coached, note))
}
