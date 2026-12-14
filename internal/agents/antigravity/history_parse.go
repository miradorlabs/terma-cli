package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type antigravityReplay struct {
	onLoss   func()
	id       string
	start    map[string]any
	identity contexttelemetry.AgentIdentity
	out      func(spool.Event) error
	refuses  func(name string, args json.RawMessage) bool
	modelFor func(step int64) (exact, latest string)

	last                int64
	pending             []spool.Event
	outcomes            map[int64]bool
	barriers            map[int64]bool
	turn                string
	model               string
	contextWindow       int64
	compactionThreshold int64
	bytes               contexttelemetry.CategoryBytes
	header              *antigravityHeader
	started             bool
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
	if !isAntigravityAuxiliaryStep(s) {
		if s.ContextWindow > 0 {
			r.contextWindow = s.ContextWindow
		}
		if s.CompactionThreshold > 0 {
			r.compactionThreshold = s.CompactionThreshold
		}
	}
	applyAntigravityByteUpdate(&r.bytes, s)
	switch {
	case s.Type == "USER_INPUT":
		if err := r.flushHeader(); err != nil {
			return err
		}
		r.turn = "turn-" + strconv.FormatInt(*s.StepIndex+1, 10)
		prompt := s
		r.header = &antigravityHeader{turn: r.turn, at: at, prompt: &prompt}
	case s.Type == "PLANNER_RESPONSE":
		if s.Model == "" && r.modelFor != nil {
			exact, latest := r.modelFor(*s.StepIndex)
			s.Model = cmp.Or(exact, r.model, latest)
		}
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
		if err := r.emit(at, antigravityCallEventWithContext(r.id, s, r.turn, r.contextWindow, r.compactionThreshold, r.bytes, r.identity)); err != nil {
			return err
		}
		if s.Content != "" {
			reply := antigravityReplyEvent(r.id, s, r.turn)
			r.identity.ApplyMap(reply.Attrs)
			if err := r.emit(at, reply); err != nil {
				return err
			}
		}
		return r.toolCalls(s, at)
	case isAntigravityCompactionStep(s.Type):
		if err := r.flushHeader(); err != nil {
			return err
		}
		return r.emit(at, antigravityCompactionEvent(r.id, s, r.turn, r.identity, r.contextWindow, r.compactionThreshold))
	case s.Type == "GENERIC":
		if s.toolResult && !s.withheld && s.Content != "" {
			resEv := antigravityResultEvent(r.id, s, r.turn)
			r.identity.ApplyMap(resEv.Attrs)
			return r.emit(at, resEv)
		}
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
		maps.Copy(attrs, r.start)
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
	promptEv := antigravityPromptEvent(r.id, *h.prompt, h.turn, true)
	r.identity.ApplyMap(promptEv.Attrs)
	if err := r.emit(time.Time{}, promptEv); err != nil {
		return err
	}
	text := h.prompt.Content
	if p, ok := antigravityPrompt(h.prompt.Content); ok {
		text = p
	}
	for _, skill := range contexttelemetry.ExtractPromptSkills(text) {
		sev := antigravitySkillEvent(r.id, sourceAntigravityTranscript, *h.prompt.StepIndex, true, h.turn, skill, semconv.TermaSkillSourcePrompt, "", "", r.identity)
		if err := r.emit(time.Time{}, sev); err != nil {
			return err
		}
	}
	return nil
}

func (r *antigravityReplay) toolCalls(s antigravityStep, at time.Time) error {
	for i, tc := range s.ToolCalls {
		stepIdx := *s.StepIndex + int64(i) + 1
		if r.barriers[stepIdx] {
			return nil
		}
		failed, ran := r.outcomes[stepIdx]
		if !ran {
			continue
		}
		in := &antigravityHookInput{ModelName: r.model, StepIdx: json.RawMessage(strconv.FormatInt(stepIdx, 10))}
		if failed {
			in.Error = "error"
		}
		in.ToolCall = &struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		}{Name: tc.Name, Args: tc.Args}
		call, ok := antigravityToolCallAttrs(in, r.turn, nil)
		if !ok {
			continue
		}
		admitted := r.refuses != nil && !r.refuses(tc.Name, tc.Args)
		skillName := ""
		if !failed && admitted {
			if sk, ok := contexttelemetry.ExtractToolSkill(tc.Name, tc.Args); ok {
				skillName = sk
				call[semconv.TermaSkillNameKey] = sk
				call[semconv.TermaSkillSourceKey] = semconv.TermaSkillSourceTool
			}
		}
		r.identity.ApplyMap(call)
		if admitted {
			if args, ok := cutArguments(tc.Args); ok {
				call[semconv.GenAIToolCallArgumentsKey] = args
			}
		}
		if err := r.emit(at, spool.Event{Name: semconv.TermaToolCallEvent, SessionID: r.id, Attrs: call}); err != nil {
			return err
		}
		if skillName != "" {
			callID, _ := call[semconv.GenAIToolCallIDKey].(string)
			sev := antigravitySkillEvent(r.id, sourceAntigravityTranscript, stepIdx, true, r.turn, skillName, semconv.TermaSkillSourceTool, tc.Name, callID, r.identity)
			if err := r.emit(time.Time{}, sev); err != nil {
				return err
			}
		}
		if files := antigravityCallEditedPaths(tc.Name, tc.Args); len(files) > 0 && !failed {
			touched := map[string]any{
				semconv.GenAIMainAgentNameKey: antigravityTool, semconv.GenAIToolNameKey: tc.Name, semconv.TermaFilesPathsKey: files,
				semconv.GenAIToolCallIDKey: call[semconv.GenAIToolCallIDKey], semconv.TermaStepIndexKey: stepIdx,
			}
			if hookrun.ShortLabel(r.turn) {
				touched[semconv.TermaTurnIDKey] = r.turn
			}
			r.identity.ApplyMap(touched)
			if err := r.emit(time.Time{}, spool.Event{Name: semconv.TermaFilesTouchedEvent, SessionID: r.id, Attrs: touched}); err != nil {
				return err
			}
		}
	}
	return nil
}

func replayAntigravity(ctx context.Context, path string, r *antigravityReplay, title func() (antigravityTitle, bool)) error {
	r.outcomes, r.barriers = readAntigravityStepRuns(path)
	var stepErr error
	_, err := readAntigravitySteps(ctx, path, antigravityCallState{Step: -1}, -1, r.refuses, func(s antigravityStep) bool {
		stepErr = r.step(s)
		return stepErr == nil
	}, r.onLoss)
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
	got, found := title()
	if !found {
		return nil
	}
	return r.emit(time.Time{}, spool.Event{Name: semconv.TermaSessionTitleEvent, SessionID: r.id, Attrs: map[string]any{
		semconv.GenAIMainAgentNameKey:  antigravityTool,
		semconv.TermaEvidenceSourceKey: cmp.Or(got.Source, sourceAntigravityAnnotations),
		semconv.TermaSessionTitleKey:   hookrun.TruncateBytes(got.Text, hookrun.TitleMaxBytes),
	}})
}
