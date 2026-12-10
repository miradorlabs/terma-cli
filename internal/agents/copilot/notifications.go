package copilot

import (
	"context"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

type promptOutput struct {
	AdditionalContext string `json:"additionalContext"`
}

func showNotifications(ctx context.Context, env hookrun.Env, sessionID string) error {
	d, ok := env.TakeNotifications(ctx, name, sessionID)
	if !ok || env.Stdout == nil {
		return nil
	}
	intro := notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("ask_user"))
	return printContext(env, notifications.Wrap(intro, d))
}

func commandNote(env hookrun.Env, msg string) error {
	return printContext(env, notifications.CommandNote(msg))
}

func printContext(env hookrun.Env, text string) error {
	if env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(promptOutput{text})
}
