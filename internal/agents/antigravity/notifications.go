package antigravity

import (
	"context"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

type antigravitySystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

type antigravityInjectedStep struct {
	SystemMessage antigravitySystemMessage `json:"systemMessage"`
}

type antigravityInjection struct {
	InjectSteps []antigravityInjectedStep `json:"injectSteps"`
}

func antigravityNotifications(ctx context.Context, env hookrun.Env, conversation string) string {
	d, ok := env.TakeNotifications(ctx, Agent{}.SourceSystem(), conversation)
	if !ok {
		return ""
	}
	return notifications.Wrap(notifications.Intro(notifications.InstructionFiles, notifications.AskInText), d)
}

func antigravityCommand(env hookrun.Env, prompt string) string {
	msg, ok := env.NotificationCommand(prompt)
	if !ok {
		return ""
	}
	return notifications.CommandNote(msg)
}

func antigravityRespond(env hookrun.Env, model string) bool {
	if model == "" || env.Stdout == nil {
		antigravityAck(env)
		return false
	}
	return json.NewEncoder(env.Stdout).Encode(antigravityInjection{InjectSteps: []antigravityInjectedStep{{SystemMessage: antigravitySystemMessage{SystemMessage: model}}}}) == nil
}
