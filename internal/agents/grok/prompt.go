package grok

import (
	"context"
	"regexp"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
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
	if !in.child() && in.SubagentID == "" {
		if msg, ok := env.NotificationCommand(in.Prompt); ok {
			recordCoachCommand(env, in)
			return blockPrompt(env, msg)
		}
	}
	coachTurn(env, in)
	if !uuidShape.MatchString(in.PromptID) {
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: name, semconv.TermaMessageIDKey: in.PromptID}
	in.liveIdentity().ApplyMap(attrs)
	if prompts, _ := env.PolicyFor(r).Content(); prompts && (Agent{}).ContentConsented(env.Consent(r)) {
		text := hookrun.TruncateBytes(in.Prompt, promptMaxBytes)
		attrs[semconv.TermaMessageTextKey] = text
		attrs[semconv.TermaMessageTruncatedKey] = len(text) < len(in.Prompt)
	}
	env.EmitFor(r, spool.Event{Name: semconv.TermaUserMessageEvent, SessionID: in.SessionID, Attrs: attrs})
	for _, skillName := range contexttelemetry.ExtractPromptSkills(in.Prompt) {
		skillAttrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
			MainAgent:      name,
			EvidenceSource: "grok_hook",
			SkillName:      skillName,
			SkillSource:    semconv.TermaSkillSourcePrompt,
			TurnID:         in.PromptID,
			Identity:       in.liveIdentity(),
		})
		env.EmitFor(r, spool.Event{Name: semconv.TermaSkillLoadedEvent, SessionID: in.SessionID, Attrs: skillAttrs})
	}
	return nil
}
