package codex

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

type promptContext struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

type promptOutput struct {
	HookSpecificOutput promptContext `json:"hookSpecificOutput"`
}

type blockOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func userPromptSubmit(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		recordCoachCommand(env, in)
		if env.Stdout == nil {
			return nil
		}
		return json.NewEncoder(env.Stdout).Encode(blockOutput{Decision: "block", Reason: msg})
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coached, notice := coachPrompt(env, in)
	note := ""
	if d, ok := env.TakeNotifications(ctx, codexSourceSystem, in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskInText), d)
	}
	return emitCoach(env, "UserPromptSubmit", coach.Join(coached, note), notice)
}
