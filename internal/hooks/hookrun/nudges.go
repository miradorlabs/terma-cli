package hookrun

import (
	"context"
	"crypto/rand"
	"io"
	"regexp"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var invalidNudgeToolChar = regexp.MustCompile(`[^A-Za-z0-9_.:-]`)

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
			semconv.TermaNudgeToolKey:     invalidNudgeToolChar.ReplaceAllString(n.Tool, "_"),
			semconv.TermaNudgeCountKey:    n.Count,
			semconv.TermaGuideIDKey:       n.GuideID,
			semconv.TermaGuideVersionKey:  n.GuideVersion,
			semconv.TermaGuideSourceKey:   n.GuideSource,
		}
		if n.HabitID != "" {
			attrs[semconv.TermaNudgeHabitIDKey] = n.HabitID
		}
		BoundedAttr(attrs, semconv.TermaTurnIDKey, turnID)
		e.EmitForSession(r, spool.Event{Name: semconv.TermaNudgeEvent, SessionID: sessionID, Attrs: attrs})
	}
}

func (e Env) WriteCoach(ctx context.Context, hook, turnID string, s coach.Session, text string) error {
	if text == "" || e.Stdout == nil {
		return nil
	}
	if _, err := io.WriteString(e.Stdout, text); err != nil {
		return err
	}
	e.EmitNudges(ctx, s.Harness, s.ID, hook, turnID, s.Nudges())
	return nil
}
