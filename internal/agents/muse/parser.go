package muse

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	maxFrameDepth   = 2
	maxPendingCalls = 512
	maxPendingTasks = 512
	maxChildren     = 256
)

type parser struct {
	onLoss func()
	c      *cursor
	root   string
	rule   contentRule
	out    sink
	quiet  bool
	lastAt time.Time
}

func (p *parser) sessionOf(name string) string {
	if name == "" {
		return p.root
	}
	return name
}

func (p *parser) line(name string, line []byte) bool { return p.frame(name, line, 0) }

func (p *parser) frame(name string, line []byte, depth int) bool {
	var e envelope
	if json.Unmarshal(line, &e) != nil {
		if p.onLoss != nil {
			p.onLoss()
		}
		return true
	}
	if e.RetainedFrame != "" {
		if depth >= maxFrameDepth {
			if p.onLoss != nil {
				p.onLoss()
			}
			return true
		}
		for _, ch := range e.Children {
			if !p.frame(name, []byte(ch.RecordJSON), depth+1) {
				return false
			}
		}
		return true
	}
	if at := e.at(); e.RecordedAt > 0 && at.After(p.lastAt) {
		p.lastAt = at
	}
	if !handled(e) || e.Stream.ID != p.sessionOf(name) || e.RecordedAt <= 0 {
		return true
	}
	if !p.record(name, e) {
		return false
	}
	if s := p.c.stream(name); e.Sequence > s.Seq {
		s.Seq = e.Sequence
	}
	return true
}

func (p *parser) send(evs ...spool.Event) bool {
	if p.quiet {
		return true
	}
	for _, ev := range evs {
		if !p.out.emit(ev) {
			return false
		}
	}
	return true
}

func (p *parser) record(name string, e envelope) bool {
	root := name == ""
	switch e.PayloadType {
	case typeMetadata:
		return p.metadata(name, e)
	case typeRuntime:
		return p.runtime(name, e)
	case typeEffectStart, typeEffectEnd:
		p.effect(name, e)
	case typeSpawn:
		if root {
			p.spawn(e)
		}
	case typeChildBound:
		if root {
			return p.bind(e)
		}
	case typeResumed:
		if root {
			p.c.Resumed = max(p.c.Resumed, e.Sequence)
		}
	case typeEnd:
		if root {
			p.c.Ended = max(p.c.Ended, e.Sequence)
		}
	case typeBranch:
		if b, ok := decodeRecord[branch](e.Payload); ok && root && b.Reference.Kind == "branch" && hookrun.ShortLabel(b.Reference.Name) {
			p.c.Branch = b.Reference.Name
		}
	}
	return true
}

func (p *parser) metadata(name string, e envelope) bool {
	m, ok := decodeRecord[metadata](e.Payload)
	if !ok {
		return true
	}
	s := p.c.stream(name)
	model := cmp.Or(short(m.ModelID), s.Model)
	if name == "" {
		if p.c.Workspace == "" && filepath.IsAbs(m.WorkspaceRoot) {
			p.c.Workspace = filepath.Clean(m.WorkspaceRoot)
		}
		if p.c.Version == "" {
			p.c.Version = short(m.Build.Semver)
		}
		if !p.c.Started {
			attrs := baseAttrs()
			label(attrs, semconv.GenAIRequestModelKey, model)
			label(attrs, semconv.TermaMainAgentVersionKey, p.c.Version)
			if !p.send(newEvent(semconv.TermaSessionStartEvent, p.root, e, attrs)) {
				return false
			}
			p.c.Started = true
		}
	}
	s.Model, s.Provider = model, cmp.Or(short(m.ProviderID), s.Provider)
	p.updateStreamLimits(name, firstPositiveCount(m.ContextWindow, m.ContextWindowTokens), firstPositiveCount(m.CompactionThreshold, m.CompactionThresholdTokens))
	if len(m.SystemPrompt) > 0 {
		s.Bytes.SystemBytes = int64(len(m.SystemPrompt))
	}
	return true
}

func short(v string) string {
	if hookrun.ShortLabel(v) {
		return v
	}
	return ""
}

func (p *parser) turn(attrs map[string]any, name, run string) {
	if name == "" {
		label(attrs, semconv.TermaTurnIDKey, run)
	}
}

func (p *parser) provider(name string) string {
	if s := p.c.stream(name); s.Provider != "" {
		return s.Provider
	}
	return cmp.Or(p.c.stream("").Provider, defaultProvider)
}

func (p *parser) model(name string) string {
	if s := p.c.stream(name); s.Model != "" {
		return s.Model
	}
	if ch := p.c.Children[name]; ch != nil && ch.Model != "" {
		return ch.Model
	}
	return p.c.stream("").Model
}

func (p *parser) runtime(name string, e envelope) bool {
	var rp runPayload
	if json.Unmarshal(e.Payload, &rp) != nil {
		if p.onLoss != nil {
			p.onLoss()
		}
		return true
	}
	var ev runEvent
	if len(rp.Event) == 0 || json.Unmarshal(rp.Event, &ev) != nil {
		if p.onLoss != nil {
			p.onLoss()
		}
		return true
	}
	switch rp.Kind {
	case "task":
		return p.task(name, e, rp, ev)
	case "run":
	default:
		return true
	}
	switch ev.Kind {
	case "started":
		return p.prompt(name, e, rp.RunID, rp.RunID, ev.Prompt)
	case "inbox_item_queued":
		if ev.Source == nil || ev.Source.Source != "user_steer" {
			return true
		}
		text := ev.Body
		if ev.Payload != nil && ev.Payload.Prompt != "" {
			text = ev.Payload.Prompt
		}
		return p.prompt(name, e, e.ID, rp.RunID, text)
	case "assistant_message_committed":
		return p.reply(name, e, rp.RunID, ev)
	case "model_completed":
		return p.completed(name, e, rp.RunID, ev)
	case "goal_usage_attribution":
		return p.auxiliary(name, e, rp.RunID, ev)
	case "compaction", "context_compacted", "conversation_compacted":
		return p.compactionEvent(name, e, rp.RunID, ev)
	case "assistant_tool_calls_committed":
		p.calls(name, rp.RunID, ev.ToolCalls)
	case "tool_result_batch_committed":
		return p.results(name, e, ev.Results)
	case "workflow_child_lifecycle":
		if name == "" {
			return p.lifecycle(e, rp.RunID, ev)
		}
	}
	return true
}

func (p *parser) prompt(name string, e envelope, id, run, text string) bool {
	if text == "" {
		return true
	}
	attrs := evidenceAttrs()
	label(attrs, semconv.TermaMessageIDKey, id)
	p.turn(attrs, name, run)
	p.agentIdentity(name).ApplyMap(attrs)
	if p.rule.prompts {
		messageText(attrs, text)
	}
	if !p.send(newEvent(semconv.TermaUserMessageEvent, p.sessionOf(name), e, attrs)) {
		return false
	}
	p.c.stream(name).Bytes.MessagesBytes += int64(len(text))
	return p.emitPromptSkills(name, e, run, text)
}

func (p *parser) reply(name string, e envelope, run string, ev runEvent) bool {
	if ev.Text == "" {
		return true
	}
	s := p.c.stream(name)
	nextBytes := s.Bytes
	nextBytes.MessagesBytes += int64(len(ev.Text))
	if !p.rule.prompts {
		s.Bytes = nextBytes
		return true
	}
	attrs := evidenceAttrs()
	label(attrs, semconv.TermaMessageIDKey, ev.MessageID)
	p.turn(attrs, name, run)
	messageText(attrs, ev.Text)
	if ev.Phase == "commentary" {
		attrs[semconv.TermaMessagePhaseKey] = ev.Phase
	}
	label(attrs, semconv.GenAIRequestModelKey, p.model(name))
	p.agentIdentity(name).ApplyMap(attrs)
	contexttelemetry.ApplyContextWindowMap(attrs, s.ContextWindow, s.CompactionThreshold)
	nextBytes.ApplyMap(attrs)
	if !p.send(newEvent(semconv.TermaAssistantMessageEvent, p.sessionOf(name), e, attrs)) {
		return false
	}
	s.Bytes = nextBytes
	return true
}

func (p *parser) callAttrs(name string, e envelope, run string) map[string]any {
	attrs := evidenceAttrs()
	label(attrs, semconv.TermaModelCallIDKey, e.ID)
	p.turn(attrs, name, run)
	attrs[semconv.GenAIProviderNameKey] = p.provider(name)
	return attrs
}

func (p *parser) completed(name string, e envelope, run string, ev runEvent) bool {
	p.updateStreamLimits(name, firstPositiveCount(ev.ContextWindow, ev.ContextWindowTokens), firstPositiveCount(ev.CompactionThreshold, ev.CompactionThresholdTokens))
	model := cmp.Or(short(ev.Model), p.model(name))
	attrs := p.callAttrs(name, e, run)
	label(attrs, semconv.GenAIRequestModelKey, model)
	attrs[semconv.TermaOperationStatusKey] = "completed"
	if d, there, ok := count(ev.DurationMS); there && ok {
		attrs[semconv.TermaOperationDurationMsKey] = d
	}
	if ev.FinishReason != nil && hookrun.ShortLabel(*ev.FinishReason) {
		attrs[semconv.GenAIResponseFinishReasonsKey] = []string{*ev.FinishReason}
	}
	if ch := p.c.Children[name]; name != "" && ch != nil {
		label(attrs, semconv.GenAIRequestReasoningLevelKey, ch.Effort)
	}
	readTokens(ev.Usage).into(attrs)
	p.applyContext(name, attrs, true)
	if !p.send(newEvent(semconv.TermaModelCallEvent, p.sessionOf(name), e, attrs)) {
		return false
	}
	if model != "" {
		p.c.stream(name).Model = model
	}
	return true
}

func (p *parser) task(name string, e envelope, rp runPayload, ev runEvent) bool {
	id := cmp.Or(ev.TaskID, rp.TaskID)
	if id == "" {
		return true
	}
	s := p.c.stream(name)
	switch ev.Kind {
	case "proposed":
		if strings.HasPrefix(ev.TaskKind, "model.") && len(s.Tasks) < maxPendingTasks {
			s.Tasks[id] = rp.RunID
		}
	case "completed":
		delete(s.Tasks, id)
	case "failed", "cancelled":
		run, tracked := s.Tasks[id]
		if !tracked {
			return true
		}
		attrs := p.callAttrs(name, e, cmp.Or(run, rp.RunID))
		label(attrs, semconv.GenAIRequestModelKey, p.model(name))
		attrs[semconv.TermaUsageStatusKey] = semconv.TermaUsageStatusUnavailable
		attrs[semconv.TermaOperationStatusKey] = "error"
		if ev.Kind == "cancelled" {
			attrs[semconv.TermaOperationStatusKey] = "aborted"
		}
		p.applyContext(name, attrs, false)
		if !p.send(newEvent(semconv.TermaModelCallEvent, p.sessionOf(name), e, attrs)) {
			return false
		}
		delete(s.Tasks, id)
	}
	return true
}

func (p *parser) auxiliary(name string, e envelope, run string, ev runEvent) bool {
	var a attribution
	if len(ev.Record) == 0 || json.Unmarshal(ev.Record, &a) != nil {
		if p.onLoss != nil {
			p.onLoss()
		}
		return true
	}
	if a.Quantity.Reported == nil || !*a.Quantity.Reported || a.Owner.OwnerType != "reminder_child" && a.UsageFamily != "compaction" {
		return true
	}
	attrs := evidenceAttrs()
	label(attrs, semconv.TermaModelCallIDKey, a.UsageID)
	if _, ok := attrs[semconv.TermaModelCallIDKey]; !ok {
		return true
	}
	attrs[semconv.TermaModelCallCategoryKey] = semconv.TermaModelCallCategoryAuxiliary
	attrs[semconv.GenAIProviderNameKey] = p.provider(name)
	attrs[semconv.TermaOperationStatusKey] = "completed"
	readTokens(&a.Quantity).into(attrs)
	p.agentIdentity(name).ApplyMap(attrs)
	if !p.send(newEvent(semconv.TermaModelCallEvent, p.sessionOf(name), e, attrs)) {
		return false
	}
	if a.UsageFamily == "compaction" {
		p.updateStreamLimits(name, firstPositiveCount(a.ContextWindow, a.ContextWindowTokens), firstPositiveCount(a.CompactionThreshold, a.CompactionThresholdTokens))
		trigger := contexttelemetry.NormalizeCompactionTrigger(cmp.Or(a.Trigger, a.Reason), a.Auto)
		preTokens := firstPositiveCount(a.PreTokens, a.TokensBefore)
		postTokens := firstPositiveCount(a.PostTokens, a.TokensAfter)
		return p.emitCompaction(name, e, run, a.UsageID, trigger, preTokens, postTokens, a.Summary)
	}
	return true
}
