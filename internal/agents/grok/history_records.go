package grok

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	grokHistoryBatch  = 256
	grokContentMax    = 60 << 10
	grokErrorMax      = 4 << 10
	grokTermaScope    = "terma-cli"
	grokServiceName   = "grok-cli"
	grokSchemaVersion = "v1"
	grokCostTicks     = 10000
)

type grokRec struct {
	native bool
	event  string
	line   int64
	sub    int64
	at     int64
	attrs  []*commonpb.KeyValue
	child  string
}

type grokSink struct {
	mode    grokMode
	seg     agents.HistorySegment
	parent  string
	entry   string
	count   int
	last    int64
	native  []*logspb.LogRecord
	supp    []*logspb.LogRecord
	emit    func(agents.HistorySegment) error
	started bool
}

func (s *grokSink) stamp(at int64) int64 {
	if at <= s.last {
		at = s.last + 1
	}
	s.last = at
	return at
}

func (s *grokSink) add(r grokRec) error {
	ns := uint64(s.stamp(r.at))
	s.count++
	if s.mode != grokEmit {
		return nil
	}
	lr := &logspb.LogRecord{TimeUnixNano: ns, ObservedTimeUnixNano: ns, SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, EventName: r.event}
	if r.native {
		lr.Attributes = append([]*commonpb.KeyValue{grokKV("event.sequence", r.line*1000+r.sub)}, r.attrs...)
		s.native = append(s.native, lr)
	} else {
		lr.Body = grokValue(r.event)
		lr.Attributes = r.attrs
		s.supp = append(s.supp, lr)
	}
	if len(s.native)+len(s.supp) >= grokHistoryBatch {
		return s.flush()
	}
	return nil
}

func (s *grokSink) flush() error {
	if s.mode != grokEmit || len(s.native)+len(s.supp) == 0 {
		return nil
	}
	out := s.seg
	out.RecordCount = len(s.native) + len(s.supp)
	if len(s.native) > 0 {
		res := []*commonpb.KeyValue{
			grokKV(semconv.ServiceNameKey, grokServiceName), grokKV("grok_code.schema.version", grokSchemaVersion),
			grokKV("app.entrypoint", s.entry), grokKV("service.instance.id", "terma-history:"+s.seg.SessionID),
			grokKV(semconv.TermaSessionHistoricalKey, true),
		}
		if s.parent != "" {
			res = append(res, grokKV(semconv.TermaSessionParentIDKey, s.parent))
		}
		out.NativeLogs = grokLogs(res, logScope, s.native)
	}
	if len(s.supp) > 0 {
		out.SupplementalLogs = grokLogs([]*commonpb.KeyValue{
			grokKV(semconv.ServiceNameKey, grokTermaScope), grokKV(semconv.TermaSchemaVersionKey, semconv.SchemaVersion),
			grokKV(semconv.TermaSessionHistoricalKey, true),
		}, grokTermaScope, s.supp)
	}
	s.native, s.supp = nil, nil
	return s.emit(out)
}

func (r *grokReplay) ensureStart(at int64) error {
	if r.sink.started || r.start == nil {
		return nil
	}
	r.sink.started = true
	startAt := cmp.Or(r.firstAt, at)
	for _, s := range []string{r.summary.CreatedAt, r.meta.StartedAt} {
		if t, ok := parseGrokTime(s); ok {
			startAt = t.UnixNano()
		}
	}
	return r.sink.add(grokRec{event: semconv.TermaSessionStartEvent, at: startAt, attrs: r.suppAttrs(r.start)})
}

func (r *grokReplay) suppAttrs(extra map[string]any) []*commonpb.KeyValue {
	attrs := []*commonpb.KeyValue{grokKV(semconv.SessionIDKey, r.id), grokKV(semconv.GenAIMainAgentNameKey, name), grokKV(semconv.TermaSessionHistoricalKey, true)}
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		if k == semconv.SessionIDKey || k == semconv.GenAIMainAgentNameKey {
			continue
		}
		attrs = append(attrs, grokKV(k, extra[k]))
	}
	return attrs
}

func (r *grokReplay) subagentType() string {
	if !r.summary.subagent() {
		return ""
	}
	return cmp.Or(r.meta.SubagentType, r.summary.AgentName)
}

func (r *grokReplay) emitTurn(t *grokTurn, done *grokUpdate, lineNo, at int64) error {
	promptID := ""
	if done != nil && uuidShape.MatchString(done.PromptID) {
		promptID = done.PromptID
	} else if uuidShape.MatchString(t.promptID) {
		promptID = t.promptID
	}
	turnNo := r.turnIdx
	stableID := cmp.Or(promptID, hookrun.EvidenceID(r.id+"\x00turn\x00"+strconv.Itoa(turnNo)))
	model := cmp.Or(t.model, r.summary.CurrentModelID)
	common := []*commonpb.KeyValue{grokKV(semconv.SessionIDKey, r.id), grokKV("turn_number", int64(turnNo)), grokKV("prompt.id", stableID), grokKV(semconv.TermaSessionHistoricalKey, true)}
	common = grokAppendIdentityOTLP(common, r.identity())
	native := func(line, sub, at int64, event string, attrs ...*commonpb.KeyValue) grokRec {
		return grokRec{native: true, event: event, line: line, sub: sub, at: at, attrs: append(slices.Clone(common), attrs...)}
	}
	var recs []grokRec
	if len(t.user) > 0 {
		text := t.prompt()
		for i, sk := range contexttelemetry.ExtractPromptSkills(text) {
			recs = append(recs, r.skillSuppRec(t.userLine, int64(10+i), t.userAt, sk, semconv.TermaSkillSourcePrompt, "", "", promptID))
		}
		if promptID != "" {
			extra := map[string]any{semconv.TermaMessageIDKey: promptID}
			r.identity().ApplyMap(extra)
			if kind := r.subagentType(); hookrun.ShortLabel(kind) {
				extra[semconv.GenAIAgentNameKey] = kind
			}
			cut := hookrun.TruncateBytes(text, promptMaxBytes)
			extra[semconv.TermaMessageTextKey], extra[semconv.TermaMessageTruncatedKey] = cut, len(cut) < len(text)
			recs = append(recs, grokRec{event: semconv.TermaUserMessageEvent, line: t.userLine, at: t.userAt, attrs: r.suppAttrs(extra)})
		}
	}
	for i, ps := range t.promptSkills {
		recs = append(recs, r.skillSuppRec(ps.line, int64(10+i), ps.at, ps.name, semconv.TermaSkillSourcePrompt, "", "", promptID))
	}
	for _, tool := range t.tools {
		if !tool.inherited {
			recs = append(recs, r.toolRecords(tool, model, promptID, native)...)
		}
	}
	for _, c := range t.compacts {
		attrs := []*commonpb.KeyValue{grokKV("model", model)}
		if c.before != nil {
			attrs = append(attrs, grokKV("tokens_before", *c.before))
			if *c.before > 0 {
				attrs = append(attrs, grokKV(semconv.TermaCompactionPreTokensKey, *c.before))
			}
		}
		if c.after != nil {
			attrs = append(attrs, grokKV("tokens_after", *c.after))
			if *c.after > 0 {
				attrs = append(attrs, grokKV(semconv.TermaCompactionPostTokensKey, *c.after))
			}
		}
		if c.trigger != "" {
			attrs = append(attrs, grokKV(semconv.TermaCompactionTriggerKey, c.trigger))
		}
		attrs = contexttelemetry.AppendContextWindowOTLP(attrs, cmp.Or(c.contextWindow, r.contextWindow), cmp.Or(c.compactionThreshold, r.compactionThreshold))
		if c.startAt > 0 && c.at >= c.startAt {
			attrs = append(attrs, grokKV("duration_ms", (c.at-c.startAt)/1e6))
		}
		recs = append(recs, native(c.line, 0, c.at, "grok_code.compaction", attrs...))
		recs = append(recs, r.compactionSuppRec(c, model, promptID))
	}
	for _, e := range t.ends {
		if rec, ok := r.finishedRecord(e); ok {
			recs = append(recs, rec)
		}
	}
	if done != nil {
		recs = append(recs, r.usageRecords(done, lineNo, at, model, native)...)
	}
	if text := t.reply.String(); t.replied && len(text) > 0 && (done != nil || promptID != "") {
		attrs := []*commonpb.KeyValue{grokKV("response_length", int64(len(text))), grokKV("response", hookrun.TruncateBytes(text, grokContentMax))}
		recs = append(recs, native(cmp.Or(lineNo, t.firstLine), 999, cmp.Or(at, t.userAt), "grok_code.assistant_response", attrs...))
	}
	slices.SortStableFunc(recs, func(a, b grokRec) int {
		return cmp.Or(cmp.Compare(a.line, b.line), cmp.Compare(a.sub, b.sub))
	})
	recs = slices.DeleteFunc(recs, func(rec grokRec) bool {
		ended := rec.child != "" && r.ended[rec.child]
		if rec.child != "" {
			r.ended[rec.child] = true
		}
		return ended
	})
	if done != nil || len(recs) > 0 {
		r.turnIdx++
	}
	if len(recs) == 0 {
		return nil
	}
	if err := r.ensureStart(recs[0].at); err != nil {
		return err
	}
	for _, rec := range recs {
		if err := r.sink.add(rec); err != nil {
			return err
		}
	}
	return nil
}

func (r *grokReplay) usageRecords(done *grokUpdate, lineNo, at int64, model string, native func(int64, int64, int64, string, ...*commonpb.KeyValue) grokRec) []grokRec {
	u := done.Usage
	if u == nil {
		if done.StopReason == "" || done.StopReason == "cancelled" {
			return nil
		}
		attrs := []*commonpb.KeyValue{grokKV("model", model), grokKV("error_category", done.StopReason)}
		if done.ElapsedMs != nil && *done.ElapsedMs >= 0 {
			attrs = append(attrs, grokKV("duration_ms", *done.ElapsedMs))
		}
		return []grokRec{native(lineNo, 0, at, "grok_code.api_error", attrs...)}
	}
	if r.mode == grokEmit {
		r.usage.fill(at, u)
	}
	keys := slices.DeleteFunc(slices.Sorted(maps.Keys(u.ModelUsage)), func(k string) bool { return u.ModelUsage[k] == nil })
	type modelRow struct {
		model string
		usage *grokModelUsage
	}
	var rows []modelRow
	hasPrimary := false
	for _, k := range keys {
		m := k
		if len(keys) == 1 && model != "" && k == model+"-build" {
			m = model
		}
		if model != "" && (m == model || m == model+"-build") {
			hasPrimary = true
		}
		rows = append(rows, modelRow{m, u.ModelUsage[k]})
	}
	if len(rows) == 0 {
		top := u.grokModelUsage
		rows = append(rows, modelRow{model, &top})
		hasPrimary = true
	}
	stop := done.StopReason
	if stop == "end_turn" {
		stop = "stop"
	}
	snap := r.bytes.Snapshot("")
	var out []grokRec
	for i, row := range rows {
		mu := row.usage
		aux := len(rows) > 1 && hasPrimary && model != "" && row.model != model && row.model != model+"-build"
		attrs := []*commonpb.KeyValue{
			grokKV("model", row.model), grokKV("input_tokens", mu.InputTokens), grokKV("output_tokens", mu.OutputTokens),
			grokKV("reasoning_tokens", mu.ReasoningTokens), grokKV("cache_read_tokens", mu.CachedReadTokens),
			grokKV("cache_creation_tokens", mu.CacheCreationTokens),
		}
		attrs = append(attrs, grokKV(semconv.TermaCallCategoryKey, contexttelemetry.CallCategory(aux)))
		if !aux {
			attrs = contexttelemetry.AppendContextWindowOTLP(attrs, r.contextWindow, r.compactionThreshold)
			attrs = snap.AppendOTLP(attrs)
		}
		if mu.APIDurationMs != nil && *mu.APIDurationMs >= 0 {
			attrs = append(attrs, grokKV("duration_ms", *mu.APIDurationMs))
		}
		if stop != "" {
			attrs = append(attrs, grokKV("stop_reason", stop))
		}
		if mu.CostUsdTicks != nil && *mu.CostUsdTicks >= 0 {
			attrs = append(attrs, grokKV("cost_usd_micros", (*mu.CostUsdTicks+grokCostTicks/2)/grokCostTicks))
		}
		out = append(out, native(lineNo, int64(i), at, "grok_code.api_request", attrs...))
	}
	return out
}

func (r *grokReplay) finish() error {
	if r.sink.count > 0 && !r.summary.subagent() && r.start == nil {
		if title := hookrun.TruncateBytes(strings.TrimSpace(r.summary.GeneratedTitle), hookrun.TitleMaxBytes); title != "" {
			at := int64(0)
			if t, ok := parseGrokTime(r.summary.UpdatedAt); ok {
				at = t.UnixNano()
			}
			attrs := r.suppAttrs(map[string]any{semconv.TermaEvidenceSourceKey: sourceGrokSummary, semconv.TermaSessionTitleKey: title})
			if err := r.sink.add(grokRec{event: semconv.TermaSessionTitleEvent, at: at, attrs: attrs}); err != nil {
				return err
			}
		}
	}
	return r.sink.flush()
}

func grokLogs(res []*commonpb.KeyValue, scope string, records []*logspb.LogRecord) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  &resourcepb.Resource{Attributes: res},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: scope}, LogRecords: records}},
	}}}
}

func grokKV(k string, v any) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: grokValue(v)}
}

func grokValue(v any) *commonpb.AnyValue {
	switch x := v.(type) {
	case string:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x}}
	case bool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
	case int:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case int64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: x}}
	case []string:
		vals := make([]*commonpb.AnyValue, 0, len(x))
		for _, s := range x {
			vals = append(vals, grokValue(s))
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: vals}}}
	}
	return &commonpb.AnyValue{}
}
