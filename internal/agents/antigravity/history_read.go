package antigravity

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"slices"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/histmeta"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	antigravityHistoryBatch = 256
	antigravityTermaScope   = "terma-cli"
)

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if opts.OnLoss != nil {
		ctx = context.WithValue(ctx, freshRead{}, true)
	}
	emit = histmeta.Emit(opts, emit)
	appData, ok := antigravityHistoryAppData(file.Path, file.SessionID)
	if !ok {
		return fmt.Errorf("antigravity history: %w", fs.ErrNotExist)
	}
	summary, _, err := readAntigravitySummaries(ctx, appData, []string{file.SessionID}).lookup(file.SessionID)
	if err != nil {
		return err
	}
	place, placed := resolveSummaryWorkspace(summary)
	if len(summary.workspaces) == 0 && !summary.pbErr {
		if fallback, parentID, ok := resolveAntigravityMetaWorkspace(ctx, appData, file.SessionID); ok {
			place, placed = fallback, true
			if summary.parentID == "" {
				summary.parentID = parentID
			}
		}
	}
	seg := agents.HistorySegment{
		SourceSystem: Agent{}.Name(), SessionID: file.SessionID,
		Cwd: place.cwd, FallbackRepoURL: place.repoURL, FallbackBranch: place.branch,
	}
	refuses := antigravityHistoryRefuses(func() []string {
		return antigravityHistoryCwds(appData, file.SessionID, place.cwd, summary.workspaces)
	}, opts.AdmitPath)
	var title func() (antigravityTitle, bool)
	if placed {
		title = func() (antigravityTitle, bool) { return antigravityHistoryTitle(ctx, appData, file.SessionID) }
	}
	if !opts.IncludeSupplemental {
		count := 0
		r := &antigravityReplay{onLoss: opts.OnLoss, id: file.SessionID, out: func(spool.Event) error { count++; return nil }, refuses: refuses}
		if err := replayAntigravity(ctx, file.Path, r, title); err != nil || count == 0 {
			return err
		}
		seg.RecordCount = count
		return emit(seg)
	}
	if !placed {
		return nil
	}
	var (
		modelsLoaded bool
		models       antigravityTrajectoryModels
	)
	modelFor := func(step int64) (string, string) {
		if !modelsLoaded {
			modelsLoaded = true
			if m, err := readAntigravityTrajectoryModels(ctx, antigravityTrajectoryDBPath(appData, file.SessionID)); err == nil {
				models = m
			}
		}
		return models.exactForStep(step), models.latest
	}
	start, identity := antigravityParentLink(file.SessionID, summary, opts.ParentPresent)
	r := &antigravityReplay{onLoss: opts.OnLoss, id: file.SessionID, start: start, identity: identity, refuses: refuses, modelFor: modelFor}
	var batch []spool.Event
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		out := seg
		out.SupplementalLogs = antigravityLogs(batch)
		out.RecordCount = len(batch)
		batch = nil
		return emit(out)
	}
	r.out = func(e spool.Event) error {
		batch = append(batch, e)
		if len(batch) >= antigravityHistoryBatch {
			return flush()
		}
		return nil
	}
	if err := replayAntigravity(ctx, file.Path, r, title); err != nil {
		return err
	}
	return flush()
}

func antigravityParentLink(id string, child antigravitySummary, present func(string) bool) (map[string]any, contexttelemetry.AgentIdentity) {
	parentID := child.parentID
	if parentID == "" || parentID == id || !session.ValidID(parentID) || present == nil || !present(parentID) {
		return nil, contexttelemetry.AgentIdentity{}
	}
	agentName := ""
	if hookrun.ShortLabel(child.agentName) {
		agentName = child.agentName
	}
	identity := contexttelemetry.AgentIdentity{
		AgentID:       id,
		ParentAgentID: parentID,
		AgentName:     agentName,
		IsSubagent:    true,
	}
	link := map[string]any{semconv.TermaSessionParentIDKey: parentID}
	identity.ApplyMap(link)
	return link, identity
}

func antigravityHistoryTitle(ctx context.Context, appData, id string) (antigravityTitle, bool) {
	title, found, err := readAntigravityTitleForWith(ctx, appData, id, t3state.ReadTitleCached)
	if err != nil || !found {
		return antigravityTitle{}, false
	}
	return title, true
}

func antigravityLogs(events []spool.Event) *logspb.LogsData {
	records := make([]*logspb.LogRecord, 0, len(events))
	for _, e := range events {
		records = append(records, antigravityLogRecord(e))
	}
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
			{Key: semconv.ServiceNameKey, Value: antigravityAnyValue(antigravityTermaScope)},
			{Key: semconv.TermaSchemaVersionKey, Value: antigravityAnyValue(semconv.SchemaVersion)},
			{Key: semconv.TermaSessionHistoricalKey, Value: antigravityAnyValue(true)},
		}},
		ScopeLogs: []*logspb.ScopeLogs{{
			Scope:      &commonpb.InstrumentationScope{Name: antigravityTermaScope},
			LogRecords: records,
		}},
	}}}
}

func antigravityLogRecord(e spool.Event) *logspb.LogRecord {
	attrs := []*commonpb.KeyValue{{Key: semconv.SessionIDKey, Value: antigravityAnyValue(e.SessionID)}}
	for _, k := range slices.Sorted(maps.Keys(e.Attrs)) {
		if k == hookrun.AttrProjectID || k == semconv.SessionIDKey {
			continue
		}
		attrs = append(attrs, &commonpb.KeyValue{Key: k, Value: antigravityAnyValue(e.Attrs[k])})
	}
	ns := uint64(e.Time.UnixNano())
	return &logspb.LogRecord{
		TimeUnixNano:         ns,
		ObservedTimeUnixNano: ns,
		SeverityNumber:       logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		SeverityText:         "INFO",
		EventName:            e.Name,
		Body:                 antigravityAnyValue(e.Name),
		Attributes:           attrs,
	}
}

func antigravityAnyValue(v any) *commonpb.AnyValue {
	switch x := v.(type) {
	case nil:
		return &commonpb.AnyValue{}
	case string:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x}}
	case bool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
	case int:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case int64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: x}}
	case float64:
		if x == float64(int64(x)) {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: x}}
	case []string:
		return antigravityArray(x)
	case []any:
		return antigravityArray(x)
	case map[string]any:
		kvs := make([]*commonpb.KeyValue, 0, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			kvs = append(kvs, &commonpb.KeyValue{Key: k, Value: antigravityAnyValue(x[k])})
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: kvs}}}
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprint(v)}}
}

func antigravityArray[T any](items []T) *commonpb.AnyValue {
	values := make([]*commonpb.AnyValue, 0, len(items))
	for _, item := range items {
		values = append(values, antigravityAnyValue(item))
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
}
