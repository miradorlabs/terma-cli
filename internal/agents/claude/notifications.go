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
	return json.NewEncoder(env.Stdout).Encode(promptOutput{promptContext{HookEventName: "UserPromptSubmit", AdditionalContext: notifications.Wrap(claudeIntro, d)}})
}

func harnessTurn(prompt string) bool {
	p := strings.TrimSpace(prompt)
	return strings.HasPrefix(p, "<task-notification>") || strings.HasPrefix(p, "<system-reminder>")
}

const claudeIntro = `Terma has new feedback on this session. Handle it before answering the person's message:
1. Start your reply with a section headed "### 🔔 Terma". Show the [SCORE] line first (score, previous score, what to do next), then every other item as a bullet with its title in bold and its kind (a fix, a skill, a habit or a prompt tip). Keep the wording faithful and short. For a [TIP] with a better prompt, show the better prompt as a quote so the person can see how to phrase it next time.
2. Investigate every [ASK ...] item before offering it. Terma's analysis can be stale or wrong. Spend a few quick read-only checks, never edits, on each:
   - Is the problem still real? Look at this session's later turns and the current state of the files, settings or tools the fix touches.
   - Is the fix already in place, or already covered by an existing rule in the instruction files (AGENTS.md, CLAUDE.md) or your memory?
   - Would the fix help this person and this repository, or is it generic or aimed at the wrong place?
   Give each item a verdict with one line of evidence: "worth applying", "already covered", "no longer applies" or "not useful". Show the verdicts in the section.
3. Ask only about the items whose verdict is "worth applying", with the AskUserQuestion tool, one question per item, up to four in one call. Header "Terma". Question: "Terma suggests: <title>. Apply the fix?" Give two options: "Apply" (its description says exactly what you will change, from the fix prompt) and "Skip". If none are worth applying, say so and ask nothing.
4. For each item the person applies, carry out its fix prompt now as the next task (for a skill, install or load it from its source). For a rule, show the exact text and the file it goes in before writing it.
5. [HABIT] and [TIP] items are for the person only: show them and never act on them; never run a better prompt.
Then answer the person's message.`
