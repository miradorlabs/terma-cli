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
	return json.NewEncoder(env.Stdout).Encode(promptOutput{notifications.Wrap(intro, d)})
}
