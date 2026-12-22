package grok

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

type notifyContext struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

type notifyOutput struct {
	HookSpecificOutput notifyContext `json:"hookSpecificOutput"`
}

func deliverNotifications(ctx context.Context, env hookrun.Env, in *grokHookInput) error {
	if in.child() || env.Stdout == nil {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	coached, s := coachAfterTool(env, in)
	note := ""
	if d, ok := env.TakeNotifications(ctx, Agent{}.SourceSystem(), in.SessionID); ok {
		intro := notifications.IntroWhen(grokWhen, notifications.InstructionFiles, notifications.AskWithTool("ask_user_question"))
		note = notifications.Wrap(intro, d)
	}
	text := coach.Join(coached, note)
	if text == "" {
		return nil
	}
	const hook = "PostToolUse"
	if err := json.NewEncoder(env.Stdout).Encode(notifyOutput{notifyContext{HookEventName: hook, AdditionalContext: text}}); err != nil {
		return err
	}
	env.EmitNudges(ctx, name, in.SessionID, hook, in.PromptID, s.Nudges())
	return nil
}

const grokWhen = "This arrived mid-turn, after a tool call: finish the current task first."

type blockOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func blockPrompt(env hookrun.Env, msg string) error {
	if env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(blockOutput{Decision: "block", Reason: msg})
}
