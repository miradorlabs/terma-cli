package copilot

import (
	"context"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

type promptOutput struct {
	AdditionalContext string `json:"additionalContext"`
}

func showNotifications(ctx context.Context, env hookrun.Env, in *hookInput) error {
	coached, s := coachPrompt(env, in)
	note := ""
	if d, ok := env.TakeNotifications(ctx, name, in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("ask_user")), d)
	}
	return printCoach(ctx, env, "UserPromptSubmit", s, coach.Join(coached, note))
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
