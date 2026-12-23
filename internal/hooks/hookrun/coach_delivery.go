package hookrun

import (
	"io"
	"maps"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func (e Env) WriteCoach(text string) error {
	if text == "" || e.Stdout == nil {
		return nil
	}
	_, err := io.WriteString(e.Stdout, text)
	return err
}

func (e Env) Append(events ...spool.Event) error {
	return e.Spool.Append(e.stampGuides(events)...)
}

func (e Env) AppendAsCollected(events ...spool.Event) error {
	return e.Spool.AppendAsCollected(e.stampGuides(events)...)
}

func (e Env) stampGuides(events []spool.Event) []spool.Event {
	out := make([]spool.Event, len(events))
	for i, ev := range events {
		out[i] = e.stampGuide(ev)
	}
	return out
}

func (e Env) stampGuide(ev spool.Event) spool.Event {
	lane := spool.Lane{Account: ev.Account, NoPerson: ev.NoPerson}
	if lane == (spool.Lane{}) {
		lane = e.lane()
	}
	at := ev.Time
	if at.IsZero() {
		at = e.Time()
	}
	g, ok := coach.SessionGuide(e.StateDir, laneName(lane), ev.SessionID, at)
	if !ok {
		return ev
	}
	attrs := make(map[string]any, len(ev.Attrs)+3)
	maps.Copy(attrs, ev.Attrs)
	attrs[semconv.TermaGuideIDKey] = g.ID
	attrs[semconv.TermaGuideVersionKey] = g.Version
	attrs[semconv.TermaGuideSourceKey] = g.Source
	ev.Attrs = attrs
	return ev
}
