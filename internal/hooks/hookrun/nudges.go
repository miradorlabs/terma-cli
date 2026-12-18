package hookrun

import (
	"context"
	"crypto/rand"
	"io"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func (e Env) EmitNudges(ctx context.Context, agent, sessionID, hook, turnID string, nudges []coach.Nudge) {
	if len(nudges) == 0 {
		return
	}
	r, ok := e.Open(ctx, sessionID, e.Cwd)
	if !ok {
		return
	}
	for _, n := range nudges {
		if !n.Deliverable() {
			continue
		}
		attrs := map[string]any{
			semconv.GenAIMainAgentNameKey: agent,
			semconv.TermaObservationIDKey: rand.Text(),
			semconv.TermaHookEventKey:     hook,
			semconv.TermaNudgeKindKey:     n.Kind,
			semconv.TermaNudgeToolKey:     n.Tool,
			semconv.TermaNudgeCountKey:    n.Count,
			semconv.TermaNudgeTextKey:     n.Text,
			semconv.TermaGuideIDKey:       n.GuideID,
			semconv.TermaGuideVersionKey:  n.GuideVersion,
			semconv.TermaGuideSourceKey:   n.GuideSource,
		}
		BoundedAttr(attrs, semconv.TermaTurnIDKey, turnID)
		e.EmitForSession(r, spool.Event{Name: semconv.TermaNudgeEvent, SessionID: sessionID, Attrs: attrs})
	}
}

func (e Env) WriteCoach(ctx context.Context, hook string, s coach.Session, text string) error {
	if text == "" || e.Stdout == nil {
		return nil
	}
	if _, err := io.WriteString(e.Stdout, text); err != nil {
		return err
	}
	e.EmitNudges(ctx, s.Harness, s.ID, hook, "", s.Nudges())
	return nil
}
