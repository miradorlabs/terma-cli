package muse

import (
	"cmp"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const workflowRunPrefix = "workflow-run-model-tool-"

func (p *parser) spawn(e envelope) {
	s, ok := decodeRecord[spawn](e.Payload)
	if !ok || s.SubagentID == "" || len(p.c.Subagents) >= maxChildren {
		return
	}
	agent := defaultSubagentName
	if def := s.AdmittedExecution.Definition; def.Source == "built_in" && short(def.ResolvedID) != "" {
		agent = def.ResolvedID
	}
	p.c.Subagents[s.SubagentID] = agent
}

func (p *parser) childFor(id, subagentID string) *child {
	ch := p.c.Children[id]
	if ch == nil {
		if len(p.c.Children) >= maxChildren {
			return nil
		}
		ch = &child{}
		p.c.Children[id] = ch
	}
	if ch.Agent == "" {
		ch.Agent = cmp.Or(p.c.Subagents[subagentID], defaultSubagentName)
	}
	return ch
}

func (p *parser) bind(e envelope) bool {
	b, ok := decodeRecord[bound](e.Payload)
	if !ok || !session.ValidID(b.ChildSessionID) || b.ChildSessionID == p.root {
		return true
	}
	ch := p.childFor(b.ChildSessionID, b.SubagentID)
	if ch == nil || ch.Linked {
		return true
	}
	attrs := baseAttrs()
	attrs[semconv.TermaSessionParentIDKey] = p.root
	label(attrs, semconv.GenAIAgentNameKey, ch.Agent)
	label(attrs, semconv.GenAIRequestModelKey, cmp.Or(ch.Model, p.model("")))
	label(attrs, semconv.TermaMainAgentVersionKey, p.c.Version)
	if !p.send(newEvent(semconv.TermaSessionStartEvent, b.ChildSessionID, e, attrs)) {
		return false
	}
	ch.Linked = true
	return true
}

func subagentStatus(terminal string) (string, bool) {
	switch terminal {
	case "completed":
		return "completed", true
	case "failed", "error":
		return "error", true
	case "cancelled", "canceled", "aborted":
		return "aborted", true
	}
	return "", false
}

func (p *parser) lifecycle(e envelope, run string, ev runEvent) bool {
	id := ev.SessionStream.ID
	if !session.ValidID(id) || id == p.root {
		return true
	}
	ch := p.childFor(id, ev.ChildID)
	if ch == nil {
		return true
	}
	switch ev.Status {
	case "started":
		if ch.Called {
			return true
		}
		model := cmp.Or(short(ev.ModelID), ch.Model, p.model(""))
		effort := ""
		if rr := ev.RoutingReceipt; rr != nil && rr.Effort != nil {
			effort = short(rr.Effort.Resolved)
		}
		attrs := baseAttrs()
		attrs[semconv.TermaAgentIDKey] = id
		label(attrs, semconv.GenAIAgentNameKey, ch.Agent)
		label(attrs, semconv.GenAIToolCallIDKey, strings.TrimPrefix(ev.WorkflowRunID, workflowRunPrefix))
		label(attrs, semconv.TermaTurnIDKey, run)
		label(attrs, semconv.GenAIRequestModelKey, model)
		attrs[semconv.TermaOperationStatusKey] = "async_launched"
		if !p.send(newEvent(semconv.TermaSubagentCallEvent, p.root, e, attrs)) {
			return false
		}
		ch.Called, ch.Model, ch.Effort = true, model, cmp.Or(effort, ch.Effort)
	case "terminal":
		status, known := subagentStatus(ev.Terminal)
		if ch.Ended || !known {
			return true
		}
		attrs := evidenceAttrs()
		attrs[semconv.TermaAgentIDKey] = id
		label(attrs, semconv.GenAIAgentNameKey, ch.Agent)
		label(attrs, semconv.TermaTurnIDKey, run)
		label(attrs, semconv.GenAIRequestModelKey, cmp.Or(ch.Model, p.model("")))
		attrs[semconv.TermaOperationStatusKey] = status
		if d, there, ok := count(ev.DurationMS); there && ok {
			attrs[semconv.TermaOperationDurationMsKey] = d
		}
		if !p.send(newEvent(semconv.TermaSubagentEndEvent, p.root, e, attrs)) {
			return false
		}
		ch.Ended = true
	}
	return true
}
