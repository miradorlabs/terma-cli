package antigravity

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const sourceAntigravityTranscript = "antigravity_transcript"

const (
	antigravitySubagentMarker  = "Created the following subagent:"
	antigravitySubagentsMarker = "Created the following subagents:"
)

func antigravityCallEvent(id string, s antigravityStep, turn string) spool.Event {
	return antigravityCallEventWithContext(id, s, turn, 0, 0, contexttelemetry.CategoryBytes{}, contexttelemetry.AgentIdentity{})
}

func antigravityCallEventWithContext(id string, s antigravityStep, turn string, window, threshold int64, cb contexttelemetry.CategoryBytes, identity contexttelemetry.AgentIdentity) spool.Event {
	step := *s.StepIndex
	a := map[string]any{
		semconv.GenAIMainAgentNameKey:  antigravityTool,
		semconv.TermaEvidenceSourceKey: sourceAntigravityTranscript,
		semconv.TermaModelCallIDKey:    "step-" + strconv.FormatInt(step, 10),
		semconv.TermaStepIndexKey:      step,
	}
	hookrun.BoundedAttr(a, semconv.GenAIRequestModelKey, s.Model)
	if hookrun.ShortLabel(turn) {
		a[semconv.TermaTurnIDKey] = turn
	}
	switch s.Status {
	case "DONE":
		a[semconv.TermaOperationStatusKey] = "completed"
	case "ERROR":
		a[semconv.TermaOperationStatusKey] = "error"
	}
	isAux := isAntigravityAuxiliaryStep(s)
	contexttelemetry.ApplyCallCategoryMap(a, isAux)
	if isAux {
		contexttelemetry.ApplyContextWindowMap(a, s.ContextWindow, s.CompactionThreshold)
	} else {
		contexttelemetry.ApplyContextWindowMap(a, cmp.Or(s.ContextWindow, window), cmp.Or(s.CompactionThreshold, threshold))
		cb.ApplyMap(a)
	}
	identity.ApplyMap(a)
	input, inPresent, inOK := hookrun.JSONNumber(s.InputTokens, true)
	cached, cachePresent, cacheOK := hookrun.JSONNumber(s.CacheReadTokens, true)
	output, outPresent, outOK := hookrun.JSONNumber(s.OutputTokens, true)
	switch {
	case (inPresent && !inOK) || (cachePresent && !cacheOK) || (outPresent && !outOK):
		a[semconv.TermaUsageStatusKey] = semconv.TermaUsageStatusInvalid
	case !inPresent && !cachePresent && !outPresent:
		a[semconv.TermaUsageStatusKey] = semconv.TermaUsageStatusUnavailable
	default:
		a[semconv.TermaUsageStatusKey] = semconv.TermaUsageStatusPartial
		if inPresent {
			a[semconv.GenAIUsageInputTokensKey] = int64(input + cached)
		}
		if cachePresent {
			a[semconv.GenAIUsageCacheReadInputTokensKey] = int64(cached)
		}
		if outPresent {
			a[semconv.GenAIUsageOutputTokensKey] = int64(output)
		}
	}
	return spool.Event{Name: semconv.TermaModelCallEvent, SessionID: id, Attrs: a}
}

func antigravityLineTime(s antigravityStep, now time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339, s.CreatedAt); err == nil && !t.After(now) {
		return t
	}
	return now
}

func antigravityLineAttrs(s antigravityStep, turn string) map[string]any {
	a := map[string]any{
		semconv.GenAIMainAgentNameKey:  antigravityTool,
		semconv.TermaEvidenceSourceKey: sourceAntigravityTranscript,
		semconv.TermaStepIndexKey:      *s.StepIndex,
	}
	if hookrun.ShortLabel(turn) {
		a[semconv.TermaTurnIDKey] = turn
	}
	return a
}

func antigravityStepID(s antigravityStep) string {
	return "step-" + strconv.FormatInt(*s.StepIndex, 10)
}

func antigravityPromptEvent(id string, s antigravityStep, turn string, withText bool) spool.Event {
	a := antigravityLineAttrs(s, turn)
	a[semconv.TermaMessageIDKey] = antigravityStepID(s)
	if !withText {
		return spool.Event{Name: semconv.TermaUserMessageEvent, SessionID: id, Attrs: a}
	}
	if text, ok := antigravityPrompt(s.Content); ok {
		a[semconv.TermaMessageTextKey], a[semconv.TermaMessageTruncatedKey] = cutText(text)
	}
	return spool.Event{Name: semconv.TermaUserMessageEvent, SessionID: id, Attrs: a}
}

func antigravityReplyEvent(id string, s antigravityStep, turn string) spool.Event {
	a := antigravityLineAttrs(s, turn)
	a[semconv.TermaMessageIDKey] = antigravityStepID(s)
	a[semconv.TermaMessageTextKey], a[semconv.TermaMessageTruncatedKey] = cutText(s.Content)
	hookrun.BoundedAttr(a, semconv.GenAIRequestModelKey, s.Model)
	return spool.Event{Name: semconv.TermaAssistantMessageEvent, SessionID: id, Attrs: a}
}

func antigravityResultEvent(id string, s antigravityStep, turn string) spool.Event {
	a := antigravityLineAttrs(s, turn)
	a[semconv.GenAIToolCallIDKey] = antigravityStepID(s)
	a[semconv.GenAIToolCallResultKey] = cutResult(s.Content)
	return spool.Event{Name: semconv.TermaToolResultEvent, SessionID: id, Attrs: a}
}

func antigravitySubagents(content string) []string {
	var rest string
	switch {
	case strings.Contains(content, antigravitySubagentsMarker):
		_, rest, _ = strings.Cut(content, antigravitySubagentsMarker)
	case strings.Contains(content, antigravitySubagentMarker):
		_, rest, _ = strings.Cut(content, antigravitySubagentMarker)
	default:
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(rest))
	var out []string
	for {
		var child struct {
			ConversationID string `json:"conversationId"`
		}
		if dec.Decode(&child) != nil {
			break
		}
		if session.ValidID(child.ConversationID) {
			out = append(out, child.ConversationID)
		}
	}
	return out
}
