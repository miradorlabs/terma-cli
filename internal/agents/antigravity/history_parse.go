package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type antigravityReplay struct {
	id    string
	start map[string]any
	out   func(spool.Event) error

	last    int64
	pending []spool.Event
	turn    string
	model   string
	header  *antigravityHeader
	started bool
	refuses func(name string, args json.RawMessage) bool
}

type antigravityHeader struct {
	turn   string
	at     time.Time
	model  string
	prompt *antigravityStep
}

func (r *antigravityReplay) stamp(at time.Time) time.Time {
	ns := r.last + 1
	if !at.IsZero() && at.UnixNano() > r.last {
		ns = at.UnixNano()
	}
	r.last = ns
	return time.Unix(0, ns).UTC()
}

func (r *antigravityReplay) emit(at time.Time, e spool.Event) error {
	if r.last == 0 {
		if at.IsZero() {
			r.pending = append(r.pending, e)
			return nil
		}
		pending := r.pending
		r.pending = nil
		r.last = at.UnixNano() - 1
		for _, p := range pending {
			p.Time = r.stamp(time.Time{})
			if err := r.out(p); err != nil {
				return err
			}
		}
	}
	e.Time = r.stamp(at)
	return r.out(e)
}

func antigravityStepTime(s antigravityStep) time.Time {
	t, err := time.Parse(time.RFC3339, s.CreatedAt)
	if err != nil || t.Year() < 1970 || t.Year() > 2200 || t.UnixNano() <= 1 {
		return time.Time{}
	}
	return t
}

func (r *antigravityReplay) step(s antigravityStep) error {
	at := antigravityStepTime(s)
	switch s.Type {
	case "USER_INPUT":
		if err := r.flushHeader(); err != nil {
			return err
		}
		r.turn = "turn-" + strconv.FormatInt(*s.StepIndex+1, 10)
		prompt := s
		r.header = &antigravityHeader{turn: r.turn, at: at, prompt: &prompt}
	case "PLANNER_RESPONSE":
		if r.header == nil && r.turn == "" {
			r.turn = "turn-0"
			r.header = &antigravityHeader{turn: r.turn}
		}
		if h := r.header; h != nil {
			h.at, h.model = cmp.Or(h.at, at), s.Model
			if err := r.flushHeader(); err != nil {
				return err
			}
		}
		r.model = cmp.Or(s.Model, r.model)
		if err := r.emit(at, antigravityCallEvent(r.id, s, r.turn)); err != nil {
			return err
		}
		if s.Content != "" {
			return r.emit(at, antigravityReplyEvent(r.id, s, r.turn))
		}
	case "GENERIC":
		return r.generic(s, at)
	}
	return nil
}

func (r *antigravityReplay) flushHeader() error {
	h := r.header
	r.header = nil
	if h == nil {
		return nil
	}
	model := cmp.Or(h.model, r.model)
	at := h.at
	if !r.started {
		r.started = true
		attrs := map[string]any{semconv.GenAIMainAgentNameKey: antigravityTool}
		hookrun.BoundedAttr(attrs, semconv.GenAIRequestModelKey, model)
		for k, v := range r.start {
			attrs[k] = v
		}
		if err := r.emit(at, spool.Event{Name: semconv.TermaSessionStartEvent, SessionID: r.id, Attrs: attrs}); err != nil {
			return err
		}
		at = time.Time{}
	}
	obs := antigravityObservationAttrs(&antigravityHookInput{ModelName: model}, "PreInvocation", h.turn, true, nil)
	obs[semconv.TermaObservationIDKey] = hookrun.EvidenceID(r.id + "\x00PreInvocation\x00" + h.turn)
	if err := r.emit(at, spool.Event{Name: semconv.TermaSessionObservationEvent, SessionID: r.id, Attrs: obs}); err != nil {
		return err
	}
	if h.prompt == nil {
		return nil
	}
	return r.emit(time.Time{}, antigravityPromptEvent(r.id, *h.prompt, h.turn, true))
}

func (r *antigravityReplay) generic(s antigravityStep, at time.Time) error {
	if s.toolResult && s.toolCall != nil {
		failed := s.Status == "ERROR" || s.Status == "INVALID" || s.Error != ""
		in := &antigravityHookInput{ModelName: r.model, StepIdx: json.RawMessage(strconv.FormatInt(*s.StepIndex, 10))}
		in.ToolCall = &struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		}{Name: s.toolCall.Name, Args: s.toolCall.Args}
		if call, ok := antigravityToolCallAttrs(in, r.turn, nil); ok {
			if failed {
				call[semconv.TermaOperationStatusKey] = "error"
			}
			if args, ok := cutArguments(s.toolCall.Args); ok && !r.refuses(s.toolCall.Name, s.toolCall.Args) {
				call[semconv.GenAIToolCallArgumentsKey] = args
			}
			if err := r.emit(at, spool.Event{Name: semconv.TermaToolCallEvent, SessionID: r.id, Attrs: call}); err != nil {
				return err
			}
		}
		if files := antigravityCallEditedPaths(s.toolCall.Name, s.toolCall.Args); len(files) > 0 && !failed {
			touched := map[string]any{
				semconv.GenAIMainAgentNameKey: antigravityTool, semconv.GenAIToolNameKey: s.toolCall.Name, semconv.TermaFilesPathsKey: files,
				semconv.GenAIToolCallIDKey: antigravityStepID(s), semconv.TermaStepIndexKey: *s.StepIndex,
			}
			if hookrun.ShortLabel(r.turn) {
				touched[semconv.TermaTurnIDKey] = r.turn
			}
			if err := r.emit(time.Time{}, spool.Event{Name: semconv.TermaFilesTouchedEvent, SessionID: r.id, Attrs: touched}); err != nil {
				return err
			}
		}
	}
	if s.toolResult && !s.withheld && s.Content != "" {
		return r.emit(at, antigravityResultEvent(r.id, s, r.turn))
	}
	return nil
}

func replayAntigravity(ctx context.Context, path string, r *antigravityReplay, title func() (string, bool)) error {
	if r.refuses == nil {
		r.refuses = func(string, json.RawMessage) bool { return false }
	}
	var stepErr error
	_, err := readAntigravitySteps(ctx, path, antigravityCallState{Step: -1}, -1, r.refuses, func(s antigravityStep) bool {
		stepErr = r.step(s)
		return stepErr == nil
	})
	if stepErr != nil {
		return stepErr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.flushHeader(); err != nil {
		return err
	}
	if title == nil || r.last == 0 {
		return nil
	}
	text, found := title()
	if !found {
		return nil
	}
	return r.emit(time.Time{}, spool.Event{Name: semconv.TermaSessionTitleEvent, SessionID: r.id, Attrs: map[string]any{
		semconv.GenAIMainAgentNameKey:  antigravityTool,
		semconv.TermaEvidenceSourceKey: sourceAntigravityAnnotations,
		semconv.TermaSessionTitleKey:   hookrun.TruncateBytes(text, hookrun.TitleMaxBytes),
	}})
}
