package contexttelemetry

import (
	"cmp"
	"strconv"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type CompactionEvent struct {
	TimeNano            uint64
	SessionID           string
	MainAgent           string
	EvidenceSource      string
	HookEvent           string
	CaptureSurface      string
	ItemID              string
	Trigger             string
	PreTokens           int64
	PostTokens          int64
	ContextWindow       int64
	CompactionThreshold int64
	TurnID              string
	Model               string
	DurationMS          int64
	Identity            AgentIdentity
	Historical          bool
}

func compactionItemID(e CompactionEvent) string {
	if e.ItemID != "" {
		return e.ItemID
	}
	if e.TimeNano > 0 {
		return "compaction-" + strconv.FormatUint(e.TimeNano, 10)
	}
	return ""
}

func BuildCompactionAttrs(e CompactionEvent) map[string]any {
	attrs := map[string]any{
		semconv.GenAIMainAgentNameKey:         e.MainAgent,
		semconv.GenAIConversationCompactedKey: true,
		semconv.TermaEvidenceSourceKey:        e.EvidenceSource,
	}
	if e.HookEvent != "" {
		attrs[semconv.TermaHookEventKey] = e.HookEvent
	}
	if e.CaptureSurface != "" {
		attrs[semconv.TermaCaptureSurfaceKey] = e.CaptureSurface
	}
	if itemID := compactionItemID(e); itemID != "" {
		attrs[semconv.TermaCompactionItemIDKey] = itemID
	}
	if e.Trigger != "" {
		attrs[semconv.TermaCompactionTriggerKey] = e.Trigger
	}
	if e.PreTokens > 0 {
		attrs[semconv.TermaCompactionPreTokensKey] = e.PreTokens
	}
	if e.PostTokens > 0 {
		attrs[semconv.TermaCompactionPostTokensKey] = e.PostTokens
	}
	ApplyContextWindowMap(attrs, e.ContextWindow, e.CompactionThreshold)
	if e.TurnID != "" {
		attrs[semconv.TermaTurnIDKey] = e.TurnID
	}
	if e.Model != "" {
		attrs[semconv.GenAIRequestModelKey] = e.Model
	}
	if e.DurationMS > 0 {
		attrs[semconv.TermaOperationDurationMsKey] = e.DurationMS
	}
	e.Identity.ApplyMap(attrs)
	return attrs
}

func BuildCompactionLog(e CompactionEvent) *logspb.LogRecord {
	attrs := []*commonpb.KeyValue{
		strKV(semconv.SessionIDKey, e.SessionID),
		strKV(semconv.GenAIMainAgentNameKey, e.MainAgent),
		boolKV(semconv.GenAIConversationCompactedKey, true),
		strKV(semconv.TermaEvidenceSourceKey, e.EvidenceSource),
	}
	if e.HookEvent != "" {
		attrs = append(attrs, strKV(semconv.TermaHookEventKey, e.HookEvent))
	}
	if e.CaptureSurface != "" {
		attrs = append(attrs, strKV(semconv.TermaCaptureSurfaceKey, e.CaptureSurface))
	}
	if itemID := compactionItemID(e); itemID != "" {
		attrs = append(attrs, strKV(semconv.TermaCompactionItemIDKey, itemID))
	}
	if e.Trigger != "" {
		attrs = append(attrs, strKV(semconv.TermaCompactionTriggerKey, e.Trigger))
	}
	if e.PreTokens > 0 {
		attrs = append(attrs, intKV(semconv.TermaCompactionPreTokensKey, e.PreTokens))
	}
	if e.PostTokens > 0 {
		attrs = append(attrs, intKV(semconv.TermaCompactionPostTokensKey, e.PostTokens))
	}
	attrs = AppendContextWindowOTLP(attrs, e.ContextWindow, e.CompactionThreshold)
	if e.TurnID != "" {
		attrs = append(attrs, strKV(semconv.TermaTurnIDKey, e.TurnID))
	}
	if e.Model != "" {
		attrs = append(attrs, strKV(semconv.GenAIRequestModelKey, e.Model))
	}
	if e.DurationMS > 0 {
		attrs = append(attrs, intKV(semconv.TermaOperationDurationMsKey, e.DurationMS))
	}
	attrs = e.Identity.AppendOTLP(attrs)
	if e.Historical {
		attrs = append(attrs, boolKV(semconv.TermaSessionHistoricalKey, true))
	}
	return &logspb.LogRecord{
		TimeUnixNano:         e.TimeNano,
		ObservedTimeUnixNano: e.TimeNano,
		SeverityNumber:       logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		SeverityText:         "INFO",
		EventName:            semconv.TermaCompactionEvent,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: semconv.TermaCompactionEvent}},
		Attributes:           attrs,
	}
}

type SkillLoadedEvent struct {
	TimeNano       uint64
	SessionID      string
	MainAgent      string
	EvidenceSource string
	HookEvent      string
	SkillName      string
	SkillSource    string
	SkillTrigger   string
	TurnID         string
	StepIndex      int64
	HasStepIndex   bool
	ToolCallID     string
	ToolName       string
	Identity       AgentIdentity
	Historical     bool
}

func BuildSkillLoadedAttrs(e SkillLoadedEvent) map[string]any {
	trigger := cmp.Or(e.SkillTrigger, DeriveSkillTrigger(e.SkillSource, e.Identity.IsSubagent))
	attrs := map[string]any{
		semconv.GenAIMainAgentNameKey:  e.MainAgent,
		semconv.TermaEvidenceSourceKey: e.EvidenceSource,
		semconv.TermaSkillTriggerKey:   trigger,
	}
	if e.SkillName != "" {
		attrs[semconv.TermaSkillNameKey] = e.SkillName
	}
	if e.SkillSource != "" {
		attrs[semconv.TermaSkillSourceKey] = e.SkillSource
	}
	if e.HookEvent != "" {
		attrs[semconv.TermaHookEventKey] = e.HookEvent
	}
	if e.TurnID != "" {
		attrs[semconv.TermaTurnIDKey] = e.TurnID
	}
	if e.HasStepIndex {
		attrs[semconv.TermaStepIndexKey] = e.StepIndex
	}
	if e.ToolCallID != "" {
		attrs[semconv.GenAIToolCallIDKey] = e.ToolCallID
	}
	if e.ToolName != "" {
		attrs[semconv.GenAIToolNameKey] = e.ToolName
	}
	e.Identity.ApplyMap(attrs)
	return attrs
}

func BuildSkillLoadedLog(e SkillLoadedEvent) *logspb.LogRecord {
	trigger := cmp.Or(e.SkillTrigger, DeriveSkillTrigger(e.SkillSource, e.Identity.IsSubagent))
	attrs := []*commonpb.KeyValue{
		strKV(semconv.SessionIDKey, e.SessionID),
		strKV(semconv.GenAIMainAgentNameKey, e.MainAgent),
		strKV(semconv.TermaEvidenceSourceKey, e.EvidenceSource),
		strKV(semconv.TermaSkillTriggerKey, trigger),
	}
	if e.SkillName != "" {
		attrs = append(attrs, strKV(semconv.TermaSkillNameKey, e.SkillName))
	}
	if e.SkillSource != "" {
		attrs = append(attrs, strKV(semconv.TermaSkillSourceKey, e.SkillSource))
	}
	if e.HookEvent != "" {
		attrs = append(attrs, strKV(semconv.TermaHookEventKey, e.HookEvent))
	}
	if e.TurnID != "" {
		attrs = append(attrs, strKV(semconv.TermaTurnIDKey, e.TurnID))
	}
	if e.HasStepIndex {
		attrs = append(attrs, intKV(semconv.TermaStepIndexKey, e.StepIndex))
	}
	if e.ToolCallID != "" {
		attrs = append(attrs, strKV(semconv.GenAIToolCallIDKey, e.ToolCallID))
	}
	if e.ToolName != "" {
		attrs = append(attrs, strKV(semconv.GenAIToolNameKey, e.ToolName))
	}
	attrs = e.Identity.AppendOTLP(attrs)
	if e.Historical {
		attrs = append(attrs, boolKV(semconv.TermaSessionHistoricalKey, true))
	}
	return &logspb.LogRecord{
		TimeUnixNano:         e.TimeNano,
		ObservedTimeUnixNano: e.TimeNano,
		SeverityNumber:       logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		SeverityText:         "INFO",
		EventName:            semconv.TermaSkillLoadedEvent,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: semconv.TermaSkillLoadedEvent}},
		Attributes:           attrs,
	}
}

func WrapSupplementalLogs(records []*logspb.LogRecord) *logspb.LogsData {
	if len(records) == 0 {
		return nil
	}
	return &logspb.LogsData{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					strKV(semconv.ServiceNameKey, "terma-cli"),
					strKV(semconv.TermaSchemaVersionKey, semconv.SchemaVersion),
					boolKV(semconv.TermaSessionHistoricalKey, true),
				},
			},
			ScopeLogs: []*logspb.ScopeLogs{{
				Scope:      &commonpb.InstrumentationScope{Name: "terma-cli"},
				LogRecords: records,
			}},
		}},
	}
}

func AppendSupplementalRecords(existing *logspb.LogsData, records []*logspb.LogRecord) *logspb.LogsData {
	if len(records) == 0 {
		return existing
	}
	if existing == nil || len(existing.ResourceLogs) == 0 || len(existing.ResourceLogs[0].ScopeLogs) == 0 {
		return WrapSupplementalLogs(records)
	}
	existing.ResourceLogs[0].ScopeLogs[0].LogRecords = append(existing.ResourceLogs[0].ScopeLogs[0].LogRecords, records...)
	return existing
}
