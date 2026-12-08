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
	HookSpecificOutput *promptContext `json:"hookSpecificOutput,omitempty"`
	SystemMessage      string         `json:"systemMessage,omitempty"`
}

func userPromptSubmit(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	d, ok := env.TakeNotifications(ctx, codexSourceSystem, in.SessionID, notifications.Both)
	if !ok || env.Stdout == nil {
		return nil
	}
	out := promptOutput{SystemMessage: d.Person}
	if d.Model != "" {
		out.HookSpecificOutput = &promptContext{HookEventName: "UserPromptSubmit", AdditionalContext: d.Model}
	}
	return json.NewEncoder(env.Stdout).Encode(out)
}
