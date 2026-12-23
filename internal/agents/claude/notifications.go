package claude

import (
	"cmp"
	"context"
	"strings"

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

func userPromptSubmit(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		return emitContext(env, "UserPromptSubmit", notifications.CommandNote(msg))
	}
	if harnessTurn(in.Prompt) || env.Stdout == nil {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coached := coachTake(env, in)
	note := ""
	if d, ok := env.TakeNotifications(ctx, claudeSourceSystem, in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(claudeFiles, claudeAsk), d)
	}
	return emitContext(env, "UserPromptSubmit", coach.Join(coached, note))
}

func harnessTurn(prompt string) bool {
	p := strings.TrimSpace(prompt)
	return strings.HasPrefix(p, "<task-notification>") || strings.HasPrefix(p, "<system-reminder>")
}

const claudeAsk = `with AskUserQuestion, one question per item, up to four per call, header "Terma": "Apply <title>?", options "Apply" (description: one-line change summary) and "Skip". If AskUserQuestion is unavailable (headless, or in a subagent), ` + notifications.TextFallback

const claudeFiles = "the instruction files (AGENTS.md, CLAUDE.md)"
