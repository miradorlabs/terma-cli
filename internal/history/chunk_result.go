package history

import (
	"slices"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func uniqueValue(attrs []*commonpb.KeyValue, key string) *commonpb.AnyValue {
	var found *commonpb.KeyValue
	for _, kv := range attrs {
		if kv.GetKey() != key {
			continue
		}
		if found != nil {
			return nil
		}
		found = kv
	}
	return found.GetValue()
}

func matchesResult(sl *logspb.ScopeLogs, lr *logspb.LogRecord, spec *agents.HistoryResult) bool {
	return sl.GetScope().GetName() == spec.Scope && uniqueValue(lr.Attributes, "event.name").GetStringValue() == spec.Event && (lr.EventName == "" || lr.EventName == spec.Event)
}

func encodeResults(logs *logspb.LogsData, spec *agents.HistoryResult, prompts, tools bool) {
	resultField := func(kv *commonpb.KeyValue) bool {
		return kv.GetKey() == spec.InternalKey || kv.GetKey() == spec.WireKey
	}
	for _, rl := range logs.ResourceLogs {
		if rl.Resource != nil {
			rl.Resource.Attributes = slices.DeleteFunc(rl.Resource.Attributes, resultField)
		}
		for _, sl := range rl.ScopeLogs {
			if sl.Scope != nil {
				sl.Scope.Attributes = slices.DeleteFunc(sl.Scope.Attributes, resultField)
			}
			for _, lr := range sl.LogRecords {
				candidate := lr.EventName == spec.Event || slices.ContainsFunc(lr.Attributes, func(kv *commonpb.KeyValue) bool {
					return kv.GetKey() == spec.InternalKey || kv.GetKey() == "event.name" && kv.GetValue().GetStringValue() == spec.Event
				})
				if !candidate {
					continue
				}
				value := uniqueValue(lr.Attributes, spec.InternalKey)
				allowed := tools && value.GetStringValue() != "" && matchesResult(sl, lr, spec)
				if allowed && !prompts {
					name := strings.TrimSpace(uniqueValue(lr.Attributes, "tool_name").GetStringValue())
					allowed = name != "" && uniqueValue(lr.Attributes, "success").GetBoolValue() && spec.RequiresPrompts != nil && !spec.RequiresPrompts(name)
					if allowed && len(spec.PromptOnlyCalls) != 0 {
						id := uniqueValue(lr.Attributes, spec.CallIDKey).GetStringValue()
						allowed = id != "" && !spec.PromptOnlyCalls[id]
					}
				}
				if allowed && spec.InternalKey != spec.WireKey {
					allowed = !slices.ContainsFunc(lr.Attributes, func(kv *commonpb.KeyValue) bool { return kv.GetKey() == spec.WireKey })
				}
				if !allowed {
					lr.Attributes = slices.DeleteFunc(lr.Attributes, resultField)
				} else if spec.InternalKey != spec.WireKey {
					for _, kv := range lr.Attributes {
						if kv.GetKey() == spec.InternalKey {
							kv.Key = spec.WireKey
							break
						}
					}
				}
			}
		}
	}
}
