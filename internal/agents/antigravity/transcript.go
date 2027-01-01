package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const antigravityTranscriptName = "transcript_full.jsonl"

var antigravityCallDir = hookrun.AgentStateDir(Agent{}.Name(), "calls")

const antigravityCallLockWait = 3 * time.Second

const antigravityMaxDeferred = 16

func antigravityTrajectoryAppData(in *antigravityHookInput) (string, bool) {
	p := in.TranscriptPath
	if p == "" || !filepath.IsAbs(p) {
		return "", false
	}
	p = filepath.Clean(p)
	conversations := filepath.Dir(p)
	if filepath.Base(p) != in.id()+".db" || filepath.Base(conversations) != "conversations" {
		return "", false
	}
	return filepath.Dir(conversations), true
}

func antigravityTranscript(in *antigravityHookInput) string {
	if appData, ok := antigravityTrajectoryAppData(in); ok {
		return filepath.Join(appData, "brain", in.id(), ".system_generated", "logs", antigravityTranscriptName)
	}
	p := in.TranscriptPath
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	p = filepath.Clean(p)
	if filepath.Base(p) == "transcript.jsonl" {
		p = filepath.Join(filepath.Dir(p), antigravityTranscriptName)
	}
	if filepath.Base(p) != antigravityTranscriptName {
		return ""
	}
	logs := filepath.Dir(p)
	generated := filepath.Dir(logs)
	conversation := filepath.Dir(generated)
	if filepath.Base(logs) != "logs" || filepath.Base(generated) != ".system_generated" ||
		filepath.Base(conversation) != in.id() || filepath.Base(filepath.Dir(conversation)) != "brain" {
		return ""
	}
	return p
}

func (c *antigravityConversation) read(ctx context.Context) bool {
	if !c.held {
		return false
	}
	e, r, id := c.e, c.r, c.in.id()
	c.sawPrompt = false
	c.failedLoaded, c.failedSteps = false, nil
	c.sendDeferredCalls(ctx)
	own := antigravityTurnID(e, r, id)
	first := antigravityTurnNumber(own)
	prompt := int64(-1)
	if c.acp {
		if c.state.Step < 0 && c.state.Before == 0 && first >= 0 {
			first = 0
			prompt = 0
		} else if first > 0 {
			first--
			prompt = first
		}
	} else if first > 0 {
		prompt = first - 1
	}
	passed := 0
	pass := func(s antigravityStep) bool {
		if s.Type == "PLANNER_RESPONSE" {
			passed++
		}
		return true
	}
	sawPrompt := false
	next, err := readAntigravitySteps(ctx, antigravityTranscript(c.in), c.state, prompt, c.refuses, func(s antigravityStep) bool {
		if first < 0 || (*s.StepIndex < first && !s.prompt) {
			return pass(s)
		}
		if antigravityTurnID(e, r, id) != own {
			first = -1
			return pass(s)
		}
		if c.acp {
			actual := ""
			switch {
			case s.Type == "USER_INPUT":
				sawPrompt = true
				c.sawPrompt = true
				actual = "turn-" + strconv.FormatInt(*s.StepIndex+1, 10)
			case s.Type == "PLANNER_RESPONSE" && *s.StepIndex == 0 && !sawPrompt && c.state.Step < 0:
				actual = "turn-0"
			}
			if actual != "" && actual != own {
				if b, ok := setAntigravityTurnID(e, r, id, actual); ok {
					own = actual
					c.turn, c.turnBytes = actual, b
				}
			}
			if c.state.PendingPre != nil && (s.Type == "USER_INPUT" || s.Type == "PLANNER_RESPONSE") {
				c.flushPendingPre(ctx, own, antigravityLineTime(s, e.Time()), true)
			}
		}
		sent := c.send(ctx, s, own)
		if sent && *s.StepIndex > c.state.Step && isAntigravityCompactionStep(s.Type) {
			openCoach(e, c.in).Compacted()
		}
		return sent
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		e.Logf("antigravity transcript: %v", err)
	}
	if passed > 0 {
		e.CountLost(r, sendas.LostTurnEnded, passed)
	}
	next.Clock = c.state.Clock
	next.PendingPre = c.state.PendingPre
	next.EmittedToolSteps = c.state.EmittedToolSteps
	next.ContextWindow = c.state.ContextWindow
	next.CompactionThreshold = c.state.CompactionThreshold
	next.Bytes = c.state.Bytes
	next.OutcomesOffset = c.state.OutcomesOffset
	next.OutcomesTail = c.state.OutcomesTail
	next.StepOutcomes = c.state.StepOutcomes
	next.StepBarriers = c.state.StepBarriers
	next.DeferredCalls = c.state.DeferredCalls
	next.GenMetaNextIdx = c.state.GenMetaNextIdx
	next.GenMetaFileKey = c.state.GenMetaFileKey
	next.StepModels = c.state.StepModels
	next.Model = c.state.Model
	c.state = next
	return err == nil
}

func (c *antigravityConversation) flushPendingPre(ctx context.Context, turn string, at time.Time, callsRead bool) {
	p := c.state.PendingPre
	if p == nil {
		return
	}
	c.state.PendingPre = nil
	if turn == "" {
		turn = p.TurnID
	}
	in := &antigravityHookInput{
		ModelName:       c.modelFor(ctx, -1, cmp.Or(p.ModelName, c.in.ModelName)),
		InvocationNum:   p.InvocationNum,
		InitialNumSteps: p.InitialNumSteps,
		ExecutionNum:    p.ExecutionNum,
	}
	env := c.e
	if at.IsZero() {
		env.Now = c.now()
	} else {
		env.Now = c.stamp(at)
	}
	env.CaptureObservation(ctx, c.r, hookrun.Observation{
		Tool: antigravityTool, Source: sourceAntigravityHook, StateDir: antigravityObservationDir,
		SessionID: c.in.id(), Hook: "PreInvocation", TurnID: turn,
		Attrs: antigravityObservationAttrs(in, "PreInvocation", turn, callsRead, c.version),
	})
}

func (c *antigravityConversation) send(ctx context.Context, s antigravityStep, turn string) bool {
	e, r, id := c.e, c.r, c.in.id()
	at := antigravityLineTime(s, e.Time())
	if !isAntigravityAuxiliaryStep(s) {
		if s.ContextWindow > 0 {
			c.state.ContextWindow = s.ContextWindow
		}
		if s.CompactionThreshold > 0 {
			c.state.CompactionThreshold = s.CompactionThreshold
		}
	}
	applyAntigravityByteUpdate(&c.state.Bytes, s)
	switch {
	case s.Type == "USER_INPUT":
		ev := antigravityPromptEvent(id, s, turn, c.contentFor().prompts)
		ev.Time = c.stamp(at)
		if !e.EmitFor(r, ev) {
			return false
		}
		if c.contentFor().prompts {
			text := s.Content
			if p, ok := antigravityPrompt(s.Content); ok {
				text = p
			}
			for _, skill := range contexttelemetry.ExtractPromptSkills(text) {
				sev := antigravitySkillEvent(id, sourceAntigravityTranscript, *s.StepIndex, true, turn, skill, semconv.TermaSkillSourcePrompt, "", "", contexttelemetry.AgentIdentity{})
				sev.Time = c.stamp(at)
				if !e.EmitFor(r, sev) {
					return false
				}
			}
		}
		return true
	case s.Type == "PLANNER_RESPONSE":
		if s.Model == "" {
			s.Model = c.modelFor(ctx, *s.StepIndex, "")
		} else {
			c.state.Model = s.Model
		}
		ev := antigravityCallEventWithContext(id, s, turn, c.state.ContextWindow, c.state.CompactionThreshold, c.state.Bytes, contexttelemetry.AgentIdentity{})
		ev.Time = c.stamp(at)
		if !e.EmitFor(r, ev) {
			return false
		}
		if s.Content != "" && c.contentFor().prompts {
			reply := antigravityReplyEvent(id, s, turn)
			reply.Time = c.stamp(at)
			if !e.EmitFor(r, reply) {
				return false
			}
		}
		return c.sendToolCalls(ctx, s, turn, at)
	case isAntigravityCompactionStep(s.Type):
		ev := antigravityCompactionEvent(id, s, turn, contexttelemetry.AgentIdentity{}, c.state.ContextWindow, c.state.CompactionThreshold)
		ev.Time = c.stamp(at)
		return e.EmitFor(r, ev)
	case s.Type == "GENERIC":
		c.call.meet(*s.StepIndex, func() time.Time { return c.stamp(at) })
		if s.subagentResult {
			for _, child := range antigravitySubagents(s.Content) {
				if child == id {
					continue
				}
				linkAttrs := map[string]any{
					semconv.GenAIMainAgentNameKey: antigravityTool, semconv.TermaSessionParentIDKey: id,
				}
				(contexttelemetry.AgentIdentity{AgentID: child, ParentAgentID: id, IsSubagent: true}).ApplyMap(linkAttrs)
				link := spool.Event{Name: semconv.TermaSessionStartEvent, SessionID: child, Time: c.stamp(at), Attrs: linkAttrs}
				if !e.EmitFor(r, link) {
					return false
				}
			}
		}
		if !s.toolResult || s.withheld || s.Content == "" || !c.contentFor().tools {
			return true
		}
		ev := antigravityResultEvent(id, s, turn)
		ev.Time = c.stamp(at)
		return e.EmitFor(r, ev)
	}
	return true
}

func (c *antigravityConversation) sendDeferredCalls(ctx context.Context) {
	deferred := c.state.DeferredCalls
	if len(deferred) == 0 {
		return
	}
	c.state.DeferredCalls = nil
	turn := antigravityTurnID(c.e, c.r, c.in.id())
	for _, d := range deferred {
		if d.TurnID != turn {
			continue
		}
		s, ok := readAntigravityPlannerAt(antigravityTranscript(c.in), d.Offset, d.Step)
		if !ok || !c.sendToolCalls(ctx, s, turn, antigravityLineTime(s, c.e.Time())) {
			c.state.DeferredCalls = append(c.state.DeferredCalls, d)
		}
	}
}

func (c *antigravityConversation) sendToolCalls(ctx context.Context, s antigravityStep, turn string, at time.Time) bool {
	if !c.acp || len(s.ToolCalls) == 0 {
		return true
	}
	e, r, id := c.e, c.r, c.in.id()
	outcomes := c.stepOutcomes()
	hookStep, _, hasHookStep := hookrun.JSONNumber(c.in.StepIdx, true)
	model := s.Model
	if model == "" {
		model = c.modelFor(ctx, *s.StepIndex, "")
	}
	closed := false
	for step := range c.state.StepBarriers {
		closed = closed || step > *s.StepIndex
	}
	waiting := false
	for i, tc := range s.ToolCalls {
		stepIdx := *s.StepIndex + int64(i) + 1
		if c.state.StepBarriers[stepIdx] {
			break
		}
		if slices.Contains(c.state.EmittedToolSteps, stepIdx) {
			continue
		}
		failed, ended := outcomes[stepIdx]
		if !ended && hasHookStep {
			failed = c.in.Error != ""
			own := int64(hookStep) == stepIdx
			switch {
			case c.in.ToolCall != nil:
				ended = own
			case !closed:
				ended = len(s.ToolCalls) == 1 || (own && failed && i == len(s.ToolCalls)-1)
			}
		}
		if !ended {
			waiting = !closed
			continue
		}
		errText := ""
		if failed {
			errText = "error"
		}
		in := &antigravityHookInput{
			ModelName: model,
			StepIdx:   json.RawMessage(strconv.FormatInt(stepIdx, 10)),
			Error:     errText,
		}
		in.ToolCall = &struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		}{Name: tc.Name, Args: tc.Args}
		call, ok := antigravityToolCallAttrs(in, turn, c.version)
		if !ok {
			continue
		}
		refused := c.refuses(tc.Name, tc.Args)
		skillName := ""
		if errText == "" && !refused && c.contentFor().tools {
			if sk, ok := contexttelemetry.ExtractToolSkill(tc.Name, tc.Args); ok {
				skillName = sk
				call[semconv.TermaSkillNameKey] = sk
				call[semconv.TermaSkillSourceKey] = semconv.TermaSkillSourceTool
			}
		}
		if turn != "" && c.held && !refused && c.contentFor().tools {
			if args, ok := cutArguments(tc.Args); ok {
				call[semconv.GenAIToolCallArgumentsKey] = args
			}
		}
		if !e.EmitFor(r, spool.Event{Name: semconv.TermaToolCallEvent, SessionID: id, Time: c.stamp(at), Attrs: call}) {
			return false
		}
		c.markToolStep(stepIdx)
		if skillName != "" {
			callID, _ := call[semconv.GenAIToolCallIDKey].(string)
			sev := antigravitySkillEvent(id, sourceAntigravityTranscript, stepIdx, true, turn, skillName, semconv.TermaSkillSourceTool, tc.Name, callID, contexttelemetry.AgentIdentity{})
			sev.Time = c.stamp(at)
			if !e.EmitFor(r, sev) {
				return false
			}
		}
		if errText != "" {
			continue
		}
		if files := antigravityCallEditedPaths(tc.Name, tc.Args); len(files) > 0 {
			ids := map[string]any{}
			for _, k := range []string{semconv.GenAIToolCallIDKey, semconv.TermaStepIndexKey, semconv.TermaTurnIDKey} {
				if v, ok := call[k]; ok {
					ids[k] = v
				}
			}
			c.at(e).Touch(r, session.Session{ID: id, Tool: antigravityTool, Model: model}, tc.Name, files, ids)
		}
	}
	if waiting {
		deferred := append(c.state.DeferredCalls, antigravityDeferredCalls{Offset: s.offset, Step: *s.StepIndex, TurnID: turn})
		c.state.DeferredCalls = deferred[max(0, len(deferred)-antigravityMaxDeferred):]
	}
	return true
}
