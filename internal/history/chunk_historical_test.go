package history

import (
	"slices"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func histStr(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

func histBool(b bool) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: b}}
}

func histKV(key string, v *commonpb.AnyValue) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: key, Value: v}
}

var historicalDupeCases = map[string][]*commonpb.AnyValue{
	"true then false":   {histBool(true), histBool(false)},
	"false then false":  {histBool(false), histBool(false)},
	"string then false": {histStr("nope"), histBool(false)},
	"false then string": {histBool(false), histStr("true")},
	"three conflicting": {histBool(true), histStr("x"), histBool(false)},
}

func histAttrs(dupes []*commonpb.AnyValue) []*commonpb.KeyValue {
	attrs := []*commonpb.KeyValue{histKV("a.first", histStr("1"))}
	for i, v := range dupes {
		attrs = append(attrs, histKV(semconv.TermaSessionHistoricalKey, v))
		if i == 0 {
			attrs = append(attrs, histKV("a.middle", histStr("2")))
		}
	}
	return append(attrs, histKV("a.last", histStr("3")))
}

func assertOneHistoricalTrue(t *testing.T, where string, attrs []*commonpb.KeyValue) {
	t.Helper()
	var got []string
	for _, kv := range attrs {
		if kv.GetKey() == semconv.TermaSessionHistoricalKey {
			got = append(got, kv.GetValue().String())
		}
	}
	if len(got) != 1 || !propHasHistoricalTrue(attrs) {
		t.Errorf("%s: %s values %v, want exactly one bool true", where, semconv.TermaSessionHistoricalKey, got)
	}
	var order []string
	for _, kv := range attrs {
		if k := kv.GetKey(); k == "a.first" || k == "a.middle" || k == "a.last" {
			order = append(order, k)
		}
	}
	if !slices.Equal(order, []string{"a.first", "a.middle", "a.last"}) {
		t.Errorf("%s: other attributes %v, want a.first, a.middle, a.last in order", where, order)
	}
}

func dupeLogs(dupes []*commonpb.AnyValue, event string) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: histAttrs(dupes)},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			EventName:  event,
			Attributes: histAttrs(dupes),
		}}}},
	}}}
}

func TestPrepareSegmentCollapsesDuplicateHistoricalAttrs(t *testing.T) {
	t.Parallel()
	stamp := relay.StampOptions{ProjectID: "proj-1", Version: "0.0.1-test", UserID: "user-1"}
	pol := config.Policy{IncludePrompts: true, IncludeToolContent: true}
	for name, dupes := range historicalDupeCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seg := agents.HistorySegment{
				NativeLogs: dupeLogs(dupes, ""),
				NativeTraces: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
					Resource: &resourcepb.Resource{Attributes: histAttrs(dupes)},
					ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
						Name:       "s",
						Attributes: histAttrs(dupes),
					}}}},
				}}},
				SupplementalLogs: dupeLogs(dupes, semconv.TermaSkillLoadedEvent),
			}
			prepared, n := PrepareSegment(seg, nil, pol, stamp)
			if n != 3 || len(prepared.Logs.GetResourceLogs()) != 2 {
				t.Fatalf("PrepareSegment kept %d records in %d log resources, want 3 in 2", n, len(prepared.Logs.GetResourceLogs()))
			}
			for i, rl := range prepared.Logs.GetResourceLogs() {
				assertOneHistoricalTrue(t, "log resource", rl.GetResource().GetAttributes())
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						assertOneHistoricalTrue(t, "log record", lr.GetAttributes())
					}
				}
				if i == 1 {
					assertSingleStringAttr(t, rl.GetResource().GetAttributes(), semconv.ServiceVersionKey, "0.0.1-test")
					assertSingleStringAttr(t, rl.GetResource().GetAttributes(), semconv.TermaSchemaVersionKey, semconv.SchemaVersion)
				}
			}
			for _, rs := range prepared.Traces.GetResourceSpans() {
				assertOneHistoricalTrue(t, "trace resource", rs.GetResource().GetAttributes())
				for _, ss := range rs.GetScopeSpans() {
					for _, sp := range ss.GetSpans() {
						assertOneHistoricalTrue(t, "span", sp.GetAttributes())
					}
				}
			}
		})
	}
}

func assertSingleStringAttr(t *testing.T, attrs []*commonpb.KeyValue, key, want string) {
	t.Helper()
	var got []string
	for _, kv := range attrs {
		if kv.GetKey() == key {
			got = append(got, kv.GetValue().String())
		}
	}
	if len(got) != 1 || got[0] != histStr(want).String() {
		t.Errorf("%s values %v, want exactly one %q", key, got, want)
	}
}

func TestStampSupplementalCollapsesDuplicateResourceStamps(t *testing.T) {
	t.Parallel()
	msg := dupeLogs(nil, semconv.TermaSkillLoadedEvent)
	res := msg.ResourceLogs[0].Resource
	res.Attributes = append(res.Attributes,
		histKV(semconv.ServiceVersionKey, histStr("old")),
		histKV(semconv.TermaSchemaVersionKey, histStr("1")),
		histKV(semconv.ServiceVersionKey, histStr("older")),
		histKV(semconv.TermaSchemaVersionKey, histBool(false)),
	)
	stampSupplemental(msg, relay.StampOptions{Version: "9.9.9", IncludeToolContent: true})
	attrs := msg.ResourceLogs[0].Resource.Attributes
	assertSingleStringAttr(t, attrs, semconv.ServiceVersionKey, "9.9.9")
	assertSingleStringAttr(t, attrs, semconv.TermaSchemaVersionKey, semconv.SchemaVersion)
}

func TestSetHistoricalAttrKeepsNilEntriesAndAppendsWhenMissing(t *testing.T) {
	t.Parallel()
	attrs := setHistoricalAttr([]*commonpb.KeyValue{nil, histKV("a.first", histStr("1")), nil})
	if len(attrs) != 4 || attrs[0] != nil || attrs[2] != nil {
		t.Fatalf("attrs %v, want nil entries kept and one appended", attrs)
	}
	if attrs[3].GetKey() != semconv.TermaSessionHistoricalKey || !attrs[3].GetValue().GetBoolValue() {
		t.Fatalf("last attr %v, want %s=true", attrs[3], semconv.TermaSessionHistoricalKey)
	}
	if got := setHistoricalAttr(nil); len(got) != 1 || !propHasHistoricalTrue(got) {
		t.Fatalf("setHistoricalAttr(nil) = %v, want one historical=true", got)
	}
}

func TestSetRecordAttrCollapsesDuplicates(t *testing.T) {
	t.Parallel()
	lr := &logspb.LogRecord{Attributes: []*commonpb.KeyValue{
		histKV(semconv.VCSRepositoryURLFullKey, histStr("https://old.example/a")),
		histKV("a.first", histStr("1")),
		histKV(semconv.VCSRepositoryURLFullKey, histStr("https://old.example/b")),
	}}
	setRecordAttr(lr, semconv.VCSRepositoryURLFullKey, "https://github.com/org-a/app")
	assertSingleStringAttr(t, lr.Attributes, semconv.VCSRepositoryURLFullKey, "https://github.com/org-a/app")
	if len(lr.Attributes) != 2 || lr.Attributes[1].GetKey() != "a.first" {
		t.Fatalf("attrs %v, want the url first and a.first kept", lr.Attributes)
	}
}
