package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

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
	return json.NewEncoder(env.Stdout).Encode(promptOutput{promptContext{HookEventName: "UserPromptSubmit", AdditionalContext: notifications.Wrap(notifications.Intro(claudeFiles, claudeAsk), d)}})
}

func harnessTurn(prompt string) bool {
	p := strings.TrimSpace(prompt)
	return strings.HasPrefix(p, "<task-notification>") || strings.HasPrefix(p, "<system-reminder>")
}

const claudeAsk = `with the AskUserQuestion tool, one question per item, up to four in one call. Header "Terma". Question: "Terma suggests: <title>. Apply the fix?" Give two options: "Apply" (its description says exactly what you will change, from the fix prompt) and "Skip".`

const claudeFiles = "the instruction files (AGENTS.md, CLAUDE.md)"
