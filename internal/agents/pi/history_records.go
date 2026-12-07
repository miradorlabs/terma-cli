package pi

import (
	"cmp"
	"encoding/json"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const termaScope = "terma-cli"

func (p *parser) common() kvs {
	var a kvs
	a.str(semconv.SessionIDKey, p.sessionID)
	if p.fork != nil {
		a.str("pi.session.forked_from.id", p.fork.sourceID)
	}
	return a
}

func (p *parser) span(spanID []byte, spanName string, kind tracepb.Span_SpanKind, start, end float64, a kvs, failed bool) {
	status := &tracepb.Status{}
	if failed {
		status.Code = tracepb.Status_STATUS_CODE_ERROR
	}
	startNs := msNanos(start)
	p.spans = append(p.spans, &tracepb.Span{
		TraceId:           piTraceID(p.sessionID),
		SpanId:            spanID,
		Name:              spanName,
		Kind:              kind,
		StartTimeUnixNano: startNs,
		EndTimeUnixNano:   max(startNs, msNanos(end)),
		Attributes:        append(p.common(), a...),
		Status:            status,
	})
}

func (p *parser) record(event, body string, a kvs, ms float64) {
	t := msNanos(ms)
	var all kvs
	all.str("event.name", event)
	all = append(all, p.common()...)
	p.records = append(p.records, &logspb.LogRecord{
		TimeUnixNano:         t,
		ObservedTimeUnixNano: t,
		SeverityNumber:       logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		SeverityText:         "INFO",
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}},
		Attributes:           append(all, a...),
		TraceId:              piTraceID(p.sessionID),
	})
}

func (p *parser) prompt(e *piEntry) {
	text := textOf(e.Message.Content)
	ms, _ := p.entryMs(e, false)
	var a kvs
	a.str("pi.entry.id", e.ID)
	a.integer("pi.prompt.length", int64(utf16Len(text)))
	a.str("pi.turn.id", e.ID)
	p.record(name+".user_prompt", cutUTF16(text, maxText), a, ms)
	p.emitPromptSkills(text, e.ID, ms)
}

func (p *parser) customMessage(e *piEntry, n *piNode) {
	text := textOf(e.Content)
	ms, _ := p.entryMs(e, false)
	turn := n.turn()
	var a kvs
	a.str("pi.entry.id", e.ID)
	a.integer("pi.prompt.length", int64(utf16Len(text)))
	a.str("pi.turn.id", turn)
	p.record(name+".custom_message", cutUTF16(text, maxText), a, ms)
	p.emitPromptSkills(text, turn, ms, customSkillName(e))
}

func (p *parser) title(e *piEntry) {
	if strings.TrimSpace(e.Name) == "" {
		return
	}
	ms, _ := p.entryMs(e, false)
	var a kvs
	a.str("pi.entry.id", e.ID)
	p.record(name+".session.title", cutUTF16(e.Name, maxText), a, ms)
}

func (p *parser) chat(e *piEntry, n *piNode) {
	m := e.Message
	p.registerTools(e)
	failed := m.StopReason == "error" || m.StopReason == "aborted"
	start, _ := p.entryMs(e, true)
	end := start
	if d, ok := validDuration(m.DurationMs); ok {
		end = start + d
	}
	text := textOf(m.Content)
	var a kvs
	a.str("gen_ai.operation.name", "chat")
	a.str("pi.call.id", e.ID)
	a.str("pi.turn.id", n.turn())
	a.str(semconv.TermaCallCategoryKey, semconv.TermaCallCategoryConversation)
	a.str("gen_ai.provider.name", m.Provider)
	a.str(semconv.GenAIRequestModelKey, m.Model)
	a.str(semconv.GenAIResponseModelKey, m.ResponseModel)
	a.str("gen_ai.response.id", m.ResponseID)
	a.str(semconv.GenAIResponseFinishReasonsKey, m.StopReason)
	a.str("pi.thinking_level", m.ThinkingLevel)
	a.usage(m.Usage, failed)
	if l := utf16Len(text); l > 0 {
		a.integer("pi.completion.length", int64(l))
	}
	a.str("gen_ai.completion", cutUTF16(text, maxText))
	if m.StopReason == "error" {
		a.str("pi.error.message", cutUTF16(m.ErrorMessage, maxError))
	}
	a = contexttelemetry.AppendContextWindowOTLP(a, n.contextWindow, n.compactionThreshold)
	a = n.bytes.AppendOTLP(a)
	p.span(piCallSpanID(p.sessionID, e.ID), "chat "+m.Model, spanKindClient, start, end, a, m.StopReason == "error")
}

func outcomeOf(isError bool, durationMs *float64) string {
	switch {
	case !isError:
		return "ok"
	case durationMs != nil:
		return "error"
	}
	return "not_run"
}

func mcpName(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return cutUTF16(s, maxMCPName)
}

func (p *parser) toolResult(e *piEntry) {
	m := e.Message
	issuer := p.issuerOf(e.ParentID, m.ToolCallID)
	if issuer == "" || m.ToolCallID == "" {
		return
	}
	key := pendingKey{issuer, m.ToolCallID}
	pend := p.pending[key]
	delete(p.pending, key)
	toolName := cmp.Or(m.ToolName, pend.name)
	qualified := qualifyToolCallID(p.sessionID, issuer, m.ToolCallID)
	turn := ""
	if n := p.nodes[issuer]; n != nil {
		turn = n.turn()
	}
	end, _ := p.entryMs(e, true)
	start := end
	if d, ok := validDuration(m.DurationMs); ok && end-d >= 0 {
		start = end - d
	}
	outcome := outcomeOf(m.IsError, m.DurationMs)
	result := textOf(m.Content)
	file := filesOfPiTool(toolName, pend.rawPath, p.cwd, p.home)
	skill := extractPiToolSkill(toolName, pend.rawPath, pend.args, file)
	var a kvs
	a.str("gen_ai.operation.name", "execute_tool")
	a.str(semconv.GenAIToolNameKey, toolName)
	a.str(semconv.GenAIToolCallIDKey, qualified)
	a.str("pi.call.id", issuer)
	a.str("pi.turn.id", turn)
	a.str("pi.tool.outcome", outcome)
	if toolName == "bash" {
		a.exitCode(m.StructuredContent, outcome, result)
	}
	if strings.HasPrefix(toolName, "mcp__") || mcpTools[toolName] {
		if m.Details != nil {
			a.str("pi.mcp.server", mcpName(m.Details.Server))
			a.str("pi.mcp.tool", mcpName(m.Details.Tool))
		}
	}
	if file != "" {
		a.strs("pi.tool.files", []string{file})
	}
	if !m.IsError && skill != "" {
		a.str(semconv.TermaSkillNameKey, skill)
		a.str(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool)
	}
	a.str(semconv.GenAIToolCallArgumentsKey, pend.args)
	a.str(semconv.GenAIToolCallResultKey, cutUTF16(result, maxToolContent))
	p.span(piToolSpanID(qualified), "execute_tool "+toolName, spanKindInner, start, end, a, m.IsError)
	if !m.IsError && skill != "" {
		p.emitToolSkill(skill, toolName, qualified, turn, end)
	}
	if !m.IsError && editTools[toolName] && file != "" {
		p.touched(toolName, qualified, file, end)
	}
	if m.NestedCalls != nil {
		for _, nc := range m.NestedCalls.Calls {
			p.nested(nc, issuer, turn, start, end)
		}
	}
}

func (a *kvs) exitCode(structured json.RawMessage, outcome, text string) {
	if v, ok := structuredExitCode(structured); ok {
		a.num("pi.tool.exit_code", v)
		return
	}
	switch outcome {
	case "ok":
		a.integer("pi.tool.exit_code", 0)
	case "error":
		if code, ok := exitCodeOf(text); ok {
			a.integer("pi.tool.exit_code", code)
		}
	}
}

func (p *parser) nested(nc piNested, issuer, turn string, outerStart, end float64) {
	if nc.ID == "" || (nc.Status != nestedStatusOK && nc.Status != "error") {
		return
	}
	isError := nc.Status != nestedStatusOK
	start := end
	if d, ok := validDuration(nc.DurationMs); ok {
		start = max(outerStart, end-d)
	}
	var rawPath string
	var args struct {
		Path json.RawMessage `json:"path"`
	}
	if json.Unmarshal(nc.Arguments, &args) == nil && len(args.Path) > 0 {
		_ = json.Unmarshal(args.Path, &rawPath)
	}
	qualified := qualifyToolCallID(p.sessionID, issuer, nc.ID)
	outcome := outcomeOf(isError, nc.DurationMs)
	file := filesOfPiTool(nc.Name, rawPath, p.cwd, p.home)
	argsText := compactArgs(nc.Arguments)
	skill := extractPiToolSkill(nc.Name, rawPath, argsText, file)
	var a kvs
	a.str("gen_ai.operation.name", "execute_tool")
	a.str(semconv.GenAIToolNameKey, nc.Name)
	a.str(semconv.GenAIToolCallIDKey, qualified)
	a.str("pi.call.id", issuer)
	a.str("pi.turn.id", turn)
	a.str("pi.tool.outcome", outcome)
	if nc.Name == "bash" {
		a.exitCode(nil, outcome, nc.Error)
	}
	if file != "" {
		a.strs("pi.tool.files", []string{file})
	}
	if !isError && skill != "" {
		a.str(semconv.TermaSkillNameKey, skill)
		a.str(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool)
	}
	a.str(semconv.GenAIToolCallArgumentsKey, argsText)
	if isError {
		a.str(semconv.GenAIToolCallResultKey, cutUTF16(nc.Error, maxToolContent))
	}
	p.span(piToolSpanID(qualified), "execute_tool "+nc.Name, spanKindInner, start, end, a, isError)
	if !isError && skill != "" {
		p.emitToolSkill(skill, nc.Name, qualified, turn, end)
	}
	if !isError && editTools[nc.Name] && file != "" {
		p.touched(nc.Name, qualified, file, end)
	}
}

func (p *parser) touched(tool, callID, file string, ms float64) {
	if !p.supplements {
		return
	}
	t := msNanos(ms)
	var a kvs
	a.str(semconv.SessionIDKey, p.sessionID)
	a.str(semconv.GenAIMainAgentNameKey, name)
	a.str(semconv.GenAIToolNameKey, tool)
	a.str(semconv.GenAIToolCallIDKey, callID)
	a.strs(semconv.TermaFilesPathsKey, []string{file})
	a.boolean(semconv.TermaSessionHistoricalKey, true)
	p.supp = append(p.supp, &logspb.LogRecord{
		TimeUnixNano:         t,
		ObservedTimeUnixNano: t,
		EventName:            semconv.TermaFilesTouchedEvent,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: semconv.TermaFilesTouchedEvent}},
		Attributes:           a,
	})
}

func (p *parser) compaction(e *piEntry, n *piNode) {
	ms, _ := p.entryMs(e, false)
	provider, model := "", ""
	if !e.FromHook {
		if parent := p.nodes[n.parent]; parent != nil && n.parent != e.ID {
			provider, model = parent.provider, parent.model
		}
	}
	spanName := "chat"
	if model != "" {
		spanName += " " + model
	}
	trigger := contexttelemetry.NormalizeCompactionTrigger(e.Reason, nil)
	preTokens := positiveIntPtr(e.TokensBefore)
	postTokens := positiveIntPtr(e.TokensAfter)
	var a kvs
	a.str("gen_ai.operation.name", "chat")
	a.str("pi.call.id", e.ID)
	a.str("pi.call.kind", "compaction")
	a.str(semconv.TermaCallCategoryKey, semconv.TermaCallCategoryAuxiliary)
	a.str("gen_ai.provider.name", provider)
	a.str(semconv.GenAIRequestModelKey, model)
	a.usage(e.Usage, false)
	if v, ok := nonNegative(e.TokensBefore); ok {
		a.num("pi.compaction.tokens_before", v)
	}
	a.str("pi.compaction.summary", cutUTF16(e.Summary, maxText))
	a.str(semconv.TermaCompactionTriggerKey, trigger)
	if preTokens > 0 {
		a.integer(semconv.TermaCompactionPreTokensKey, preTokens)
	}
	if postTokens > 0 {
		a.integer(semconv.TermaCompactionPostTokensKey, postTokens)
	}
	a = contexttelemetry.AppendContextWindowOTLP(a, n.contextWindow, n.compactionThreshold)
	p.span(piCallSpanID(p.sessionID, e.ID), spanName, spanKindClient, ms, ms, a, false)
	p.emitCompactionEvent(e, n, model, trigger, preTokens, postTokens, ms)
}

func (p *parser) spend(e *piEntry) {
	ms, _ := p.entryMs(e, false)
	spanName := "chat"
	if e.Model != "" {
		spanName += " " + e.Model
	}
	var a kvs
	a.str("gen_ai.operation.name", "chat")
	a.str("pi.call.id", e.ID)
	a.str("pi.call.kind", e.Kind)
	a.str(semconv.TermaCallCategoryKey, semconv.TermaCallCategoryAuxiliary)
	a.str("gen_ai.provider.name", e.Provider)
	a.str(semconv.GenAIRequestModelKey, e.Model)
	a.usage(e.Usage, false)
	p.span(piCallSpanID(p.sessionID, e.ID), spanName, spanKindClient, ms, ms, a, false)
}
