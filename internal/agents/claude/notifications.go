package claude

import (
	"cmp"
	"context"
	"encoding/json"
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

type blockContext struct {
	HookEventName          string `json:"hookEventName"`
	SuppressOriginalPrompt bool   `json:"suppressOriginalPrompt"`
}

type blockOutput struct {
	Decision           string       `json:"decision"`
	Reason             string       `json:"reason"`
	HookSpecificOutput blockContext `json:"hookSpecificOutput"`
}

func userPromptSubmit(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		recordCoachCommand(env, in)
		if env.Stdout == nil {
			return nil
		}
		return json.NewEncoder(env.Stdout).Encode(blockOutput{Decision: "block", Reason: msg, HookSpecificOutput: blockContext{HookEventName: "UserPromptSubmit", SuppressOriginalPrompt: true}})
	}
	if harnessTurn(in.Prompt) {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coached, notice := coachPrompt(env, in)
	note := ""
	if d, ok := env.TakeNotifications(ctx, claudeSourceSystem, in.SessionID); ok {
		note = notifications.Wrap(notifications.Intro(claudeFiles, claudeAsk), d)
	}
	return emitCoach(env, "UserPromptSubmit", coach.Join(coached, note), notice)
}

func harnessTurn(prompt string) bool {
	p := strings.TrimSpace(prompt)
	return strings.HasPrefix(p, "<task-notification>") || strings.HasPrefix(p, "<system-reminder>")
}

const claudeAsk = `with AskUserQuestion, one question per item, up to four per call, header "Terma": "Apply <title>?", options "Apply" (description: one-line change summary) and "Skip". If AskUserQuestion is unavailable (headless, or in a subagent), ` + notifications.TextFallback

const claudeFiles = "the instruction files (AGENTS.md, CLAUDE.md)"
