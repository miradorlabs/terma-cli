package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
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
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if harnessTurn(in.Prompt) {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	d, ok := env.TakeNotifications(ctx, claudeSourceSystem, in.SessionID)
	if !ok || env.Stdout == nil {
		return nil
	}
	out := promptOutput{SystemMessage: d.Person}
	if d.Model != "" {
		out.HookSpecificOutput = &promptContext{HookEventName: "UserPromptSubmit", AdditionalContext: d.Model}
	}
	return json.NewEncoder(env.Stdout).Encode(out)
}

func harnessTurn(prompt string) bool {
	p := strings.TrimSpace(prompt)
	return strings.HasPrefix(p, "<task-notification>") || strings.HasPrefix(p, "<system-reminder>")
}
