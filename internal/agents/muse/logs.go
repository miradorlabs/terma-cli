package muse

import (
	"fmt"
	"maps"
	"slices"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const termaScope = "terma-cli"

func museLogs(events []spool.Event) *logspb.LogsData {
	records := make([]*logspb.LogRecord, 0, len(events))
	for _, e := range events {
		records = append(records, logRecord(e))
	}
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
			{Key: semconv.ServiceNameKey, Value: anyValue(termaScope)},
			{Key: semconv.TermaSchemaVersionKey, Value: anyValue(semconv.SchemaVersion)},
			{Key: semconv.TermaSessionHistoricalKey, Value: anyValue(true)},
		}},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: termaScope}, LogRecords: records}},
	}}}
}

func logRecord(e spool.Event) *logspb.LogRecord {
	attrs := []*commonpb.KeyValue{{Key: semconv.SessionIDKey, Value: anyValue(e.SessionID)}}
	for _, k := range slices.Sorted(maps.Keys(e.Attrs)) {
		if k == hookrun.AttrProjectID || k == semconv.SessionIDKey {
			continue
		}
		attrs = append(attrs, &commonpb.KeyValue{Key: k, Value: anyValue(e.Attrs[k])})
	}
	ns := uint64(e.Time.UnixNano())
	return &logspb.LogRecord{
		TimeUnixNano: ns, ObservedTimeUnixNano: ns,
		SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, SeverityText: "INFO",
		EventName: e.Name, Body: anyValue(e.Name), Attributes: attrs,
	}
}

func anyValue(v any) *commonpb.AnyValue {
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
		return arrayValue(x)
	case []any:
		return arrayValue(x)
	case map[string]any:
		kvs := make([]*commonpb.KeyValue, 0, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			kvs = append(kvs, &commonpb.KeyValue{Key: k, Value: anyValue(x[k])})
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: kvs}}}
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprint(v)}}
}

func arrayValue[T any](items []T) *commonpb.AnyValue {
	values := make([]*commonpb.AnyValue, 0, len(items))
	for _, item := range items {
		values = append(values, anyValue(item))
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
}
