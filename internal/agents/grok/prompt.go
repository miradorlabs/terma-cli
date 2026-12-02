package grok

import (
	"context"
	"regexp"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const promptMaxBytes = 16 << 10

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

func userPromptSubmit(ctx context.Context, env hookrun.Env) error {
	in, err := readInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !uuidShape.MatchString(in.PromptID) {
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: name, semconv.TermaMessageIDKey: in.PromptID}
	if in.child() && hookrun.ShortLabel(in.SubagentType) {
		attrs[semconv.GenAIAgentNameKey] = in.SubagentType
	}
	if prompts, _ := env.PolicyFor(r).Content(); prompts && (Agent{}).ContentConsented(env.Consent(r)) {
		text := hookrun.TruncateBytes(in.Prompt, promptMaxBytes)
		attrs[semconv.TermaMessageTextKey] = text
		attrs[semconv.TermaMessageTruncatedKey] = len(text) < len(in.Prompt)
	}
	env.EmitFor(r, spool.Event{Name: semconv.TermaUserMessageEvent, SessionID: in.SessionID, Attrs: attrs})
	return nil
}
