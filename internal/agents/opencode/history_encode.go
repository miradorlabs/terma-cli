//go:build !windows

package opencode

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"math"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/histmeta"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	scopeVersion  = "2"
	termaScope    = "terma-cli"
	maxText       = 64 * 1024
	maxToolText   = 16 * 1024
	maxToolTitle  = 512
	maxErrorText  = 1024
	segmentRecs   = 256
	titleEvent    = "opencode.session.title"
	promptEvent   = "opencode.user_prompt"
	ellipsis      = "…"
	nanosPerMilli = 1_000_000
)

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	emit = histmeta.Emit(opts, emit)
	if file.CompanionReadError != "" {
		return fs.ErrPermission
	}
	var sess *ocSession
	err := withOpenCodeDB(ctx, file.Path, func(tx *sql.Tx) error {
		s, err := readNormalizedSession(ctx, tx, file.SessionID)
		sess = s
		return err
	})
	if err != nil {
		return err
	}
	return encodeSession(ctx, sess, opts, emit)
}

func nanos(ms int64) uint64 { return uint64(max(ms, 1)) * nanosPerMilli }

type kvs []*commonpb.KeyValue

func (a *kvs) add(k string, v *commonpb.AnyValue) {
	*a = append(*a, &commonpb.KeyValue{Key: k, Value: v})
}

func (a *kvs) str(k, v string) {
	if v != "" {
		a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: clean(v)}})
	}
}

func (a *kvs) integer(k string, v int64) {
	a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}})
}

func (a *kvs) number(k string, v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
		a.integer(k, int64(v))
		return
	}
	a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v}})
}

func (a *kvs) boolean(k string, v bool) {
	a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v}})
}

func (a *kvs) strs(k string, v []string) {
	var values []*commonpb.AnyValue
	for _, s := range v {
		if s != "" {
			values = append(values, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: clean(s)}})
		}
	}
	if len(values) > 0 {
		a.add(k, &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}})
	}
}

type encoder struct {
	s                   *ocSession
	common              kvs
	suppCommon          kvs
	isSubagent          bool
	supp                bool
	contextWindow       int64
	compactionThreshold int64
	bytes               contexttelemetry.ByteTracker
	spans               []*tracepb.Span
	logs                []*logspb.LogRecord
	touched             []*logspb.LogRecord
	count               int
	minNanos            uint64
}

func encodeSession(ctx context.Context, s *ocSession, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	e := &encoder{s: s, supp: opts.IncludeSupplemental}
	e.common.str(semconv.SessionIDKey, s.id)
	e.suppCommon.str(semconv.SessionIDKey, s.id)
	e.common.str("opencode.version", s.version)
	if p := s.parentID; p != "" && p != s.id {
		e.isSubagent = true
		e.common.str(semconv.TermaAgentIDKey, s.id)
		e.common.boolean(semconv.TermaAgentIsSubagentKey, true)
		e.suppCommon.str(semconv.TermaAgentIDKey, s.id)
		e.suppCommon.boolean(semconv.TermaAgentIsSubagentKey, true)
		if session.ValidID(p) && opts.ParentPresent != nil && opts.ParentPresent(p) {
			e.common.str("opencode.parent_session.id", p)
			e.common.str(semconv.TermaAgentParentIDKey, p)
			e.suppCommon.str(semconv.TermaAgentParentIDKey, p)
		}
	}
	e.common.boolean(semconv.TermaSessionHistoricalKey, true)
	e.suppCommon.boolean(semconv.TermaSessionHistoricalKey, true)
	lastEmitted := -1
	for i, ev := range s.events {
		if ev.kind == evSystem {
			continue
		}
		lastEmitted = i
		if t := eventNanos(ev); e.minNanos == 0 || t < e.minNanos {
			e.minNanos = t
		}
	}
	title := strings.TrimSpace(clean(s.title))
	withTitle := lastEmitted >= 0 && !s.suppressTitle && s.parentID == "" && isRealTitle(title)
	cwd := ""
	for i, ev := range s.events {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ev.kind == evSystem {
			e.bytes.SetSystem(e.s.id, ev.systemBytes)
			continue
		}
		if e.count > 0 && (ev.cwd != cwd || e.count >= segmentRecs) {
			if err := e.flush(cwd, emit); err != nil {
				return err
			}
		}
		cwd = ev.cwd
		e.add(ev)
		if withTitle && i == lastEmitted {
			e.log(titleEvent, title, nil, e.minNanos)
		}
	}
	if e.count > 0 {
		return e.flush(cwd, emit)
	}
	return nil
}

func eventNanos(ev ocEvent) uint64 {
	switch ev.kind {
	case evPrompt:
		return nanos(ev.prompt.ms)
	case evCall:
		return nanos(ev.call.startMs)
	case evTool:
		return nanos(ev.tool.startMs)
	}
	return 0
}

func (e *encoder) flush(cwd string, emit func(agents.HistorySegment) error) error {
	seg := agents.HistorySegment{SourceSystem: name, SessionID: e.s.id, Cwd: cwd, RecordCount: e.count}
	if len(e.spans) > 0 {
		seg.NativeTraces = &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
			Resource:   resource(name),
			ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: scope, Version: scopeVersion}, Spans: e.spans}},
		}}}
	}
	if len(e.logs) > 0 {
		seg.NativeLogs = logsOf(name, scope, scopeVersion, e.logs)
	}
	if len(e.touched) > 0 {
		seg.SupplementalLogs = logsOf(termaScope, termaScope, "", e.touched)
	}
	e.spans, e.logs, e.touched, e.count = nil, nil, nil, 0
	return emit(seg)
}

func resource(service string) *resourcepb.Resource {
	var a kvs
	a.str(semconv.ServiceNameKey, service)
	if service != name {
		a.str(semconv.TermaSchemaVersionKey, semconv.SchemaVersion)
	}
	a.boolean(semconv.TermaSessionHistoricalKey, true)
	return &resourcepb.Resource{Attributes: a}
}

func logsOf(service, scopeName, version string, records []*logspb.LogRecord) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  resource(service),
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: scopeName, Version: version}, LogRecords: records}},
	}}}
}

func (e *encoder) add(ev ocEvent) {
	switch ev.kind {
	case evPrompt:
		p := ev.prompt
		e.updateContextWindow(p.contextWindow, p.compactionThreshold)
		e.bytes.AddMessages(e.s.id, int64(len(p.text)))
		var a kvs
		a.str("opencode.message.id", p.msgID)
		a.integer("opencode.prompt.length", int64(utf16Len(p.text)))
		a.str("opencode.agent", p.agent)
		if e.isSubagent {
			a.str(semconv.TermaAgentTypeKey, cmp.Or(p.agent, "subagent"))
			if p.agent != "" {
				a.str(semconv.GenAIAgentNameKey, p.agent)
			}
		}
		a.str(semconv.GenAIRequestModelKey, p.model)
		a.str("gen_ai.provider.name", p.provider)
		e.log(promptEvent, truncateUTF16(p.text, maxText), a, nanos(p.ms))
		for _, skillName := range contexttelemetry.ExtractPromptSkills(p.text) {
			e.emitSkillLoaded(skillName, semconv.TermaSkillSourcePrompt, p.msgID, "", "", p.agent, p.ms)
		}
	case evCall:
		e.call(ev.call)
	case evTool:
		e.tool(ev.tool)
	}
}

func (e *encoder) log(event, body string, a kvs, t uint64) {
	e.count++
	if !e.supp {
		return
	}
	var all kvs
	all.str("event.name", event)
	all = append(all, a...)
	e.logs = append(e.logs, &logspb.LogRecord{
		TimeUnixNano:   t,
		SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		SeverityText:   "INFO",
		Body:           &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}},
		Attributes:     append(all, e.common...),
		TraceId:        ocTraceID(e.s.id),
	})
}

func (e *encoder) suppLog(event string, a kvs, t uint64) {
	e.count++
	if !e.supp {
		return
	}
	e.touched = append(e.touched, &logspb.LogRecord{
		TimeUnixNano:   t,
		SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		EventName:      event,
		Body:           &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: event}},
		Attributes:     append(a, e.suppCommon...),
	})
}

func (e *encoder) span(spanID []byte, spanName string, kind tracepb.Span_SpanKind, startMs, endMs int64, a kvs, failed bool) {
	e.count++
	if !e.supp {
		return
	}
	status := &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK}
	if failed {
		status.Code = tracepb.Status_STATUS_CODE_ERROR
	}
	e.spans = append(e.spans, &tracepb.Span{
		TraceId:           ocTraceID(e.s.id),
		SpanId:            spanID,
		Name:              clean(spanName),
		Kind:              kind,
		StartTimeUnixNano: nanos(startMs),
		EndTimeUnixNano:   nanos(max(startMs, endMs)),
		Attributes:        append(a, e.common...),
		Status:            status,
	})
}

func (e *encoder) call(c *ocCall) {
	aux := ocIsAuxiliary(c)
	if !aux {
		e.updateContextWindow(c.contextWindow, c.compactionThreshold)
	}
	var a kvs
	a.str("gen_ai.operation.name", "chat")
	a.str("opencode.call.id", c.id)
	a.str("opencode.call.kind", c.kind)
	a.str("opencode.message.id", c.msgID)
	if c.kind == "" {
		a.str("opencode.parent_message.id", c.turn)
	}
	a.str(semconv.GenAIRequestModelKey, c.model)
	a.str("gen_ai.provider.name", c.provider)
	a.str("opencode.agent", c.agent)
	if e.isSubagent {
		a.str(semconv.TermaAgentTypeKey, cmp.Or(c.agent, "subagent"))
		if c.agent != "" {
			a.str(semconv.GenAIAgentNameKey, c.agent)
		}
	}
	a.str("opencode.compaction.reason", c.compactionReason)
	if aux {
		a.str(semconv.TermaModelCallCategoryKey, semconv.TermaModelCallCategoryAuxiliary)
		ocAppendContextWindowKVs(&a, c.contextWindow, c.compactionThreshold)
	} else {
		ocAppendContextWindowKVs(&a, cmp.Or(c.contextWindow, e.contextWindow), cmp.Or(c.compactionThreshold, e.compactionThreshold))
	}
	used := func(k string, v *float64) {
		if v != nil && (c.err == nil || *v > 0) {
			a.number(k, *v)
		}
	}
	if t := c.tokens; t != nil {
		used(semconv.GenAIUsageInputTokensKey, t.Input)
		used(semconv.GenAIUsageOutputTokensKey, t.Output)
		used("opencode.usage.reasoning_tokens", t.Reasoning)
		if t.Cache != nil {
			used(semconv.GenAIUsageCacheReadInputTokensKey, t.Cache.Read)
			used("gen_ai.usage.cache_write.input_tokens", t.Cache.Write)
		}
	}
	if c.cost != nil && (c.err == nil || *c.cost > 0) && !math.IsNaN(*c.cost) && !math.IsInf(*c.cost, 0) {
		a.add("gen_ai.usage.total_cost", &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: *c.cost}})
	}
	if c.err != nil {
		a.str(semconv.ErrorTypeKey, c.err.kind)
		a.str("opencode.error.message", truncateUTF16(c.err.message, maxErrorText))
	} else {
		a.str(semconv.GenAIResponseFinishReasonsKey, c.finish)
		if c.text != "" {
			a.integer("opencode.completion.length", int64(utf16Len(c.text)))
			a.str("gen_ai.completion", truncateUTF16(c.text, maxText))
		}
		if !aux {
			e.bytes.AddMessages(e.s.id, int64(len(c.text)))
		}
	}
	if !aux {
		ocAppendBytesKVs(&a, e.bytes.Snapshot(e.s.id))
	}
	e.span(ocSpanID("call", c.id), "chat "+c.model, tracepb.Span_SPAN_KIND_CLIENT, c.startMs, c.endMs, a, c.err != nil)
	if c.kind == "compaction" && c.err == nil {
		e.bytes.Compact(e.s.id, int64(len(c.text)))
		e.emitCompaction(c)
	}
}

func compactArgs(raw json.RawMessage) string {
	var b bytes.Buffer
	if len(raw) == 0 || json.Compact(&b, raw) != nil {
		return ""
	}
	return truncateUTF16(b.String(), maxToolText)
}

func (e *encoder) tool(t *ocTool) {
	id := t.msgID + ":" + t.callID
	e.bytes.AddTools(e.s.id, int64(len(t.input)))
	e.bytes.AddToolResult(e.s.id, t.name, int64(len(t.output)))
	skillName := ""
	if t.status == "completed" {
		skillName = ocDetectToolSkill(t)
	}
	var a kvs
	a.str("gen_ai.operation.name", "execute_tool")
	a.str(semconv.GenAIToolNameKey, t.name)
	a.str(semconv.GenAIToolCallIDKey, id)
	a.str("opencode.parent_message.id", t.turn)
	a.str("opencode.tool.status", t.status)
	if t.status == "denied" {
		a.str("opencode.tool.denial", t.denial)
	}
	if t.exit != nil {
		a.integer("opencode.tool.exit_code", *t.exit)
	}
	a.integer("opencode.tool.output_bytes", int64(utf16Len(t.output)))
	a.str("opencode.tool.subagent_session.id", t.subagent)
	if e.isSubagent {
		a.str(semconv.TermaAgentTypeKey, "subagent")
	}
	if skillName != "" {
		a.str(semconv.TermaSkillNameKey, skillName)
		a.str(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool)
	}
	a.str(semconv.GenAIToolCallArgumentsKey, compactArgs(t.input))
	a.str(semconv.GenAIToolCallResultKey, truncateUTF16(t.output, maxToolText))
	a.strs("opencode.tool.files", t.files)
	a.str("opencode.tool.title", truncateUTF16(t.title, maxToolTitle))
	e.span(ocSpanID("tool", id), "execute_tool "+t.name, tracepb.Span_SPAN_KIND_INTERNAL, t.startMs, t.endMs, a, t.status != "completed")
	if skillName != "" {
		e.emitSkillLoaded(skillName, semconv.TermaSkillSourceTool, t.turn, id, t.name, "", max(t.startMs, t.endMs))
	}
	if t.status != "completed" || !editTool(t.name) || len(t.rawFiles) == 0 {
		return
	}
	e.count++
	if !e.supp {
		return
	}
	var s kvs
	s.str(semconv.SessionIDKey, e.s.id)
	s.str(semconv.GenAIMainAgentNameKey, name)
	s.str(semconv.GenAIToolNameKey, t.name)
	s.str(semconv.GenAIToolCallIDKey, id)
	s.strs(semconv.TermaFilesPathsKey, t.rawFiles)
	s.boolean(semconv.TermaSessionHistoricalKey, true)
	ns := nanos(max(t.startMs, t.endMs))
	e.touched = append(e.touched, &logspb.LogRecord{
		TimeUnixNano:   ns,
		SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		EventName:      semconv.TermaFilesTouchedEvent,
		Body:           &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: semconv.TermaFilesTouchedEvent}},
		Attributes:     s,
	})
}
