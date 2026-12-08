package codex

import (
	"cmp"
	"context"
	"encoding/json"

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

func userPromptSubmit(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	d, ok := env.TakeNotifications(ctx, codexSourceSystem, in.SessionID)
	if !ok || env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(promptOutput{promptContext{HookEventName: "UserPromptSubmit", AdditionalContext: notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskInText), d)}})
}
