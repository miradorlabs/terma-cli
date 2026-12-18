package codex

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	codexOTLPScope      = "codex_otel.log_only"
	codexTermaScope     = "terma-cli"
	codexDefaultService = "codex_cli_rs"
	codexDefaultOrigin  = "codex_cli_rs"
	codexDefaultProv    = "OpenAI"
	codexEventTimeFmt   = "2006-01-02T15:04:05.000Z"

	codexMaxSegRecords = 256
)

func (p *codexHistoryParser) ensureSegment(ts time.Time) {
	p.emittedAny = true
	if !p.segStarted {
		p.segStarted = true
		p.segCwd = p.cwd
		p.segHasStart = false
	}
	if !p.segHasStart {
		p.segHasStart = true
		var lr *logspb.LogRecord
		if !p.scanOnly {
			lr = p.makeConversationStartRecord(ts)
		}
		p.addNative(lr)
	}
}

func (p *codexHistoryParser) uniqueNanos(kind string, ts time.Time) uint64 {
	if ts.IsZero() || ts.UnixNano() <= 0 {
		return 0
	}
	nanos := uint64(ts.UnixNano())
	if prev := p.lastEventNanos[kind]; nanos <= prev {
		nanos = prev + 1
	}
	p.lastEventNanos[kind] = nanos
	return nanos
}

func (p *codexHistoryParser) makeConversationStartRecord(eventTS time.Time) *logspb.LogRecord {
	ts := eventTS
	if ts.IsZero() {
		ts = p.metaTime
	}
	nanos := uint64(0)
	if !ts.IsZero() && ts.UnixNano() > 0 {
		nanos = uint64(ts.UnixNano())
	}
	attrs := []*commonpb.KeyValue{
		cStrKV("event.name", "codex.conversation_starts"),
		cStrKV("conversation.id", p.sessionID),
		cStrKV("provider_name", p.modelProvider),
		cStrKV("originator", p.originator),
		cBoolKV(semconv.TermaSessionHistoricalKey, true),
	}
	if p.cliVersion != "" {
		attrs = append(attrs, cStrKV("app.version", p.cliVersion))
	}
	if m := cmp.Or(p.model, p.firstModel); m != "" {
		attrs = append(attrs, cStrKV("model", m))
	}
	if e := cmp.Or(p.effort, p.firstEffort); e != "" {
		attrs = append(attrs, cStrKV("reasoning_effort", e))
	}
	if parent := p.identity.ParentAgentID; parent != "" {
		attrs = append(attrs, cStrKV(semconv.TermaSessionParentIDKey, parent))
	}
	attrs = p.identity.AppendOTLP(attrs)
	attrs = contexttelemetry.AppendContextWindowOTLP(attrs, p.contextWindow, p.compactionThreshold)
	if !ts.IsZero() {
		attrs = append(attrs, cStrKV("event.timestamp", ts.UTC().Format(codexEventTimeFmt)))
	}
	return &logspb.LogRecord{
		TimeUnixNano:         nanos,
		ObservedTimeUnixNano: nanos,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "codex.conversation_starts"}},
		Attributes:           attrs,
	}
}

func (p *codexHistoryParser) emitUserPrompt(text string, ts time.Time) error {
	if p.lastPromptText == text && p.lastPromptTurn == p.turnID {
		return nil
	}
	if err := p.flushPendingCompaction(); err != nil {
		return err
	}
	p.lastPromptText = text
	p.lastPromptTurn = p.turnID
	p.compactedInTurn = false
	if !p.scanOnly {
		p.bytes.AddMessages("", int64(len(text)))
	}
	if err := p.emitPromptSkills(text, ts); err != nil {
		return err
	}
	if p.scanOnly {
		return p.emitScanRecord(ts)
	}
	p.ensureSegment(ts)
	nanos := p.uniqueNanos("codex.user_prompt", ts)
	attrs := p.commonNativeAttrs("codex.user_prompt", ts)
	attrs = append(attrs,
		cStrKV("prompt", text),
		cIntKV("prompt_length", int64(len(text))),
	)
	p.addNative(&logspb.LogRecord{
		TimeUnixNano:         nanos,
		ObservedTimeUnixNano: nanos,
		TraceId:              p.traceBytes,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "codex.user_prompt"}},
		Attributes:           attrs,
	})
	return p.maybeFlushSegmentChunk()
}

func (p *codexHistoryParser) emitModelCall(u codexUsageNumbers, ts time.Time) error {
	p.lastPromptText = ""
	if p.scanOnly {
		return p.emitScanRecord(ts)
	}
	p.ensureSegment(ts)
	nanos := p.uniqueNanos("codex.sse_event", ts)
	attrs := p.commonNativeAttrs("codex.sse_event", ts)
	attrs = append(attrs,
		cStrKV("event.kind", "response.completed"),
		cIntKV("input_token_count", u.InputTokens),
		cIntKV("output_token_count", u.OutputTokens),
		cIntKV("cached_token_count", u.CachedInputTokens),
		cIntKV("reasoning_token_count", u.ReasoningOutputTokens),
		cIntKV("tool_token_count", u.TotalTokens),
	)
	if u.CacheWriteInputTokens > 0 {
		attrs = append(attrs, cIntKV("cache_write_token_count", u.CacheWriteInputTokens))
	}
	if p.effort != "" {
		attrs = append(attrs, cStrKV("model_reasoning_effort", p.effort))
	}
	attrs = contexttelemetry.AppendContextWindowOTLP(attrs, p.contextWindow, p.compactionThreshold)
	attrs = contexttelemetry.AppendCallCategoryOTLP(attrs, p.isAuxiliary)
	if !p.isAuxiliary {
		attrs = p.bytes.Snapshot("").AppendOTLP(attrs)
	}
	p.addNative(&logspb.LogRecord{
		TimeUnixNano:         nanos,
		ObservedTimeUnixNano: nanos,
		TraceId:              p.traceBytes,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "codex.sse_event"}},
		Attributes:           attrs,
	})
	return p.maybeFlushSegmentChunk()
}

func (p *codexHistoryParser) emitToolResult(callID, toolName, arguments, output string, limit int, success bool, durationMs int64, trace []byte, ts time.Time, mcp ...*commonpb.KeyValue) error {
	p.ensureSegment(ts)
	var skillName string
	if success && len(mcp) == 0 {
		var err error
		skillName, err = p.emitToolSkill(callID, toolName, arguments, trace, ts)
		if err != nil {
			return err
		}
	}
	nanos := uint64(0)
	if !ts.IsZero() && ts.UnixNano() > 0 {
		nanos = uint64(ts.UnixNano())
	}
	outText, truncated := codexPreview(output, limit)
	attrs := p.commonNativeAttrs("codex.tool_result", ts)
	attrs = append(attrs,
		cStrKV("call_id", callID),
		cBoolKV("success", success),
		cBoolKV("output_truncated", truncated),
	)
	attrs = append(attrs, mcp...)
	if toolName != "" {
		attrs = append(attrs, cStrKV("tool_name", toolName))
	}
	if skillName != "" {
		attrs = append(attrs,
			cStrKV(semconv.TermaSkillNameKey, skillName),
			cStrKV(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool),
		)
	}
	if arguments != "" {
		attrs = append(attrs, cStrKV("arguments", arguments))
	}
	if outText != "" {
		attrs = append(attrs, cStrKV("output", outText))
	}
	if durationMs >= 0 {
		attrs = append(attrs, cIntKV("duration_ms", durationMs))
	}
	p.addNative(&logspb.LogRecord{
		TimeUnixNano:         nanos,
		ObservedTimeUnixNano: nanos,
		TraceId:              trace,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "codex.tool_result"}},
		Attributes:           attrs,
	})
	return p.maybeFlushSegmentChunk()
}

func (p *codexHistoryParser) emitAssistantReply(msgID, text, phase string, ts time.Time) error {
	p.lastPromptText = ""
	p.ensureSegment(ts)
	cutText, truncated := cutUTF8(text, codexReplyMaxText)
	nanos := uint64(0)
	if !ts.IsZero() && ts.UnixNano() > 0 {
		nanos = uint64(ts.UnixNano())
	}
	attrs := []*commonpb.KeyValue{
		cStrKV(semconv.SessionIDKey, p.sessionID),
		cStrKV(semconv.GenAIMainAgentNameKey, codexTool),
		cStrKV(semconv.TermaEvidenceSourceKey, sourceCodexRollout),
		cStrKV(semconv.TermaMessageIDKey, msgID),
		cStrKV(semconv.TermaMessageTextKey, cutText),
		cBoolKV(semconv.TermaMessageTruncatedKey, truncated),
		cBoolKV(semconv.TermaSessionHistoricalKey, true),
	}
	if p.turnID != "" {
		attrs = append(attrs, cStrKV(semconv.TermaTurnIDKey, p.turnID))
	}
	if phase != "" {
		attrs = append(attrs, cStrKV(semconv.TermaMessagePhaseKey, phase))
	}
	if p.model != "" {
		attrs = append(attrs, cStrKV(semconv.GenAIRequestModelKey, p.model))
	}
	attrs = p.identity.AppendOTLP(attrs)
	attrs = contexttelemetry.AppendContextWindowOTLP(attrs, p.contextWindow, p.compactionThreshold)
	attrs = contexttelemetry.AppendCallCategoryOTLP(attrs, p.isAuxiliary)
	if !p.isAuxiliary {
		attrs = p.bytes.Snapshot("").AppendOTLP(attrs)
	}
	p.addSupplement(&logspb.LogRecord{
		TimeUnixNano:         nanos,
		ObservedTimeUnixNano: nanos,
		TraceId:              p.traceBytes,
		EventName:            semconv.TermaAssistantMessageEvent,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: semconv.TermaAssistantMessageEvent}},
		Attributes:           attrs,
	})
	return p.maybeFlushSegmentChunk()
}

func (p *codexHistoryParser) maybeFlushSegmentChunk() error {
	if p.segCount >= codexMaxSegRecords {
		return p.flushSegmentWithReset(false)
	}
	return nil
}

func (p *codexHistoryParser) commonNativeAttrs(eventName string, ts time.Time) []*commonpb.KeyValue {
	attrs := []*commonpb.KeyValue{
		cStrKV("event.name", eventName),
		cStrKV("conversation.id", p.sessionID),
		cStrKV("originator", p.originator),
		cBoolKV(semconv.TermaSessionHistoricalKey, true),
	}
	if p.cliVersion != "" {
		attrs = append(attrs, cStrKV("app.version", p.cliVersion))
	}
	if p.model != "" {
		attrs = append(attrs, cStrKV("model", p.model))
	}
	if !ts.IsZero() {
		attrs = append(attrs, cStrKV("event.timestamp", ts.UTC().Format(codexEventTimeFmt)))
	}
	return p.identity.AppendOTLP(attrs)
}

func (p *codexHistoryParser) flushSegment() error {
	if err := p.flushPendingCompaction(); err != nil {
		return err
	}
	return p.flushSegmentWithReset(true)
}

func (p *codexHistoryParser) flushSegmentWithReset(reset bool) error {
	if p.segCount == 0 {
		if reset {
			p.segStarted = false
			p.segHasStart = false
		}
		return nil
	}
	p.command = nil
	nativeRecs := p.segNative
	suppRecs := p.segSupplements
	count := p.segCount
	cwd := p.segCwd
	p.segNative, p.segSupplements, p.segCount = nil, nil, 0
	if reset {
		p.segStarted, p.segHasStart = false, false
	}

	seg := agents.HistorySegment{
		SourceSystem: codexSourceSystem,
		SessionID:    p.sessionID,
		Cwd:          cwd,
		RecordCount:  count,
	}
	if cwd != p.cwd {
		seg.RequiresCheckout = true
	} else {
		seg.FallbackRepoURL, seg.FallbackBranch = p.gitFor(cwd)
		seg.UnverifiedRepo = p.checkout == unknownCheckout
		if seg.FallbackRepoURL != "" || p.checkout == missingDestination {
			seg.UnverifiedRepo = config.Owner(gitx.RepositoryID(p.metaRepoURL)) == ""
		}
	}
	if len(nativeRecs) > 0 {
		resAttrs := []*commonpb.KeyValue{
			cStrKV("service.name", cmp.Or(p.originator, codexDefaultService)),
			cBoolKV(semconv.TermaSessionHistoricalKey, true),
		}
		if p.cliVersion != "" {
			resAttrs = append(resAttrs, cStrKV("service.version", p.cliVersion))
		}
		seg.NativeLogs = &logspb.LogsData{
			ResourceLogs: []*logspb.ResourceLogs{{
				Resource: &resourcepb.Resource{Attributes: resAttrs},
				ScopeLogs: []*logspb.ScopeLogs{{
					Scope:      &commonpb.InstrumentationScope{Name: codexOTLPScope, Version: p.cliVersion},
					LogRecords: nativeRecs,
				}},
			}},
		}
	}
	if len(suppRecs) > 0 {
		seg.SupplementalLogs = &logspb.LogsData{
			ResourceLogs: []*logspb.ResourceLogs{{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
					cStrKV(semconv.ServiceNameKey, codexTermaScope),
					cStrKV(semconv.TermaSchemaVersionKey, semconv.SchemaVersion),
					cBoolKV(semconv.TermaSessionHistoricalKey, true),
				}},
				ScopeLogs: []*logspb.ScopeLogs{{
					Scope:      &commonpb.InstrumentationScope{Name: codexTermaScope},
					LogRecords: suppRecs,
				}},
			}},
		}
	}
	return p.emit(seg)
}

func kindsOf(m *struct {
	ContentItemKinds []string `json:"content_item_kinds"`
}) []string {
	if m == nil {
		return nil
	}
	return m.ContentItemKinds
}

func isCodexUserPrompt(text string, hasMeta bool, kinds []string) bool {
	if hasMeta && len(kinds) > 0 {
		return slices.Contains(kinds, "user.text")
	}
	trimmed := strings.TrimSpace(text)
	for _, prefix := range []string{
		"<environment_context>", "<permissions", "<INSTRUCTIONS>",
		"<AGENTS.md>", "<collaboration_mode>", "<skills_instructions>",
	} {
		if strings.HasPrefix(trimmed, prefix) {
			return false
		}
	}
	return true
}

func joinCodexText(parts []struct {
	Type string `json:"type"`
	Text string `json:"text"`
}, wantType string) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Type == wantType || p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func decodeCodexOutput(raw json.RawMessage, name string) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(trimmed, &parts) == nil {
			var b strings.Builder
			for i, part := range parts {
				if name == "exec" && i > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(part.Text)
			}
			return b.String()
		}
	}
	return string(trimmed)
}

func (p *codexHistoryParser) handleTokenUsageRecord(raw json.RawMessage, ts time.Time) error {
	var pl struct {
		Usage *codexUsageNumbers `json:"usage"`
	}
	if json.Unmarshal(raw, &pl) != nil || pl.Usage == nil {
		return nil
	}
	p.seenUsageRecord = true
	return p.emitModelCall(*pl.Usage, ts)
}
