package codex

import (
	"cmp"
	"context"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

type promptContext struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

type promptOutput struct {
	SystemMessage      string        `json:"systemMessage,omitempty"`
	HookSpecificOutput promptContext `json:"hookSpecificOutput,omitzero"`
}

func userPromptSubmit(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		return emitContext(env, "UserPromptSubmit", notifications.CommandNote(msg))
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	note := ""
	if d, ok := env.TakeNotifications(ctx, codexSourceSystem, in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskInText), d)
	}
	return coachTake(env, in, "UserPromptSubmit", note)
}
