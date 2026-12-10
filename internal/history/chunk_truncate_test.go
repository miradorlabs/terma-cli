package history

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func truncStr(v string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}
}

func truncKV(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: truncStr(v)}
}

func truncAttr(attrs []*commonpb.KeyValue, key string) *commonpb.AnyValue {
	for _, kv := range attrs {
		if kv.GetKey() == key {
			return kv.GetValue()
		}
	}
	return nil
}

func truncEnvelope() (*logspb.ResourceLogs, *logspb.ScopeLogs) {
	rl := &logspb.ResourceLogs{Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{truncKV(semconv.MiradorProjectIDKey, "project-a")}}}
	sl := &logspb.ScopeLogs{Scope: &commonpb.InstrumentationScope{Name: "scope"}}
	return rl, sl
}

func TestFitLogRecordCutsPlainBodyAndKeepsIdentity(t *testing.T) {
	t.Parallel()
	rl, sl := truncEnvelope()
	sid := strings.Repeat("s", 120)
	lr := &logspb.LogRecord{
		EventName: "gen_ai.tool.result",
		Body:      truncStr(strings.Repeat("b", 4000)),
		Attributes: []*commonpb.KeyValue{
			truncKV("session.id", sid),
			truncKV("event.name", "gen_ai.tool.result"),
			{Key: semconv.TermaSessionHistoricalKey, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
		},
	}
	orig := proto.CloneOf(lr)
	got, ok := fitLogRecord(rl, sl, lr, 1024)
	if !ok {
		t.Fatal("fitLogRecord refused a record with one long body")
	}
	if !proto.Equal(lr, orig) {
		t.Error("fitLogRecord mutated its input")
	}
	if n := singleLogSize(rl, sl, got); n > 1024 {
		t.Errorf("fitted envelope is %d bytes, want <= 1024", n)
	}
	if body := got.GetBody().GetStringValue(); !strings.HasSuffix(body, truncatedSuffix) || !strings.HasPrefix(body, "bbbb") {
		t.Errorf("body = %q, want a cut prefix with the truncation suffix", body)
	}
	if v := truncAttr(got.Attributes, "session.id").GetStringValue(); v != sid {
		t.Errorf("session.id changed to %q", v)
	}
	if !truncAttr(got.Attributes, semconv.TermaRecordTruncatedKey).GetBoolValue() {
		t.Error("terma.record.truncated not stamped")
	}
}

func TestFitLogRecordPrefersPlainTextOverJSON(t *testing.T) {
	t.Parallel()
	rl, sl := truncEnvelope()
	js := `{"items":["` + strings.Repeat("j", 700) + `"]}`
	lr := &logspb.LogRecord{Attributes: []*commonpb.KeyValue{
		truncKV("gen_ai.input.messages", js),
		truncKV("gen_ai.output.text", strings.Repeat("p", 600)),
	}}
	got, ok := fitLogRecord(rl, sl, lr, 1024)
	if !ok {
		t.Fatal("fitLogRecord refused the record")
	}
	if v := truncAttr(got.Attributes, "gen_ai.input.messages").GetStringValue(); v != js {
		t.Errorf("JSON attribute was cut although cutting plain text sufficed")
	}
	if v := truncAttr(got.Attributes, "gen_ai.output.text").GetStringValue(); !strings.HasSuffix(v, truncatedSuffix) {
		t.Errorf("plain attribute = %q, want it cut", v)
	}
	if n := singleLogSize(rl, sl, got); n > 1024 {
		t.Errorf("fitted envelope is %d bytes", n)
	}
}

func TestFitLogRecordCutsJSONWhenPlainTextIsNotEnough(t *testing.T) {
	t.Parallel()
	rl, sl := truncEnvelope()
	js := `{"x":"` + strings.Repeat("j", 3000) + `"}`
	lr := &logspb.LogRecord{Attributes: []*commonpb.KeyValue{
		truncKV("gen_ai.input.messages", js),
		truncKV("gen_ai.output.text", strings.Repeat("p", 200)),
	}}
	got, ok := fitLogRecord(rl, sl, lr, 1024)
	if !ok {
		t.Fatal("fitLogRecord refused the record")
	}
	if v := truncAttr(got.Attributes, "gen_ai.input.messages").GetStringValue(); !strings.HasSuffix(v, truncatedSuffix) {
		t.Error("JSON attribute was not cut")
	}
	if n := singleLogSize(rl, sl, got); n > 1024 {
		t.Errorf("fitted envelope is %d bytes", n)
	}
}

func TestFitLogRecordCutsOnRuneBoundariesAndNestedValues(t *testing.T) {
	t.Parallel()
	rl, sl := truncEnvelope()
	lr := &logspb.LogRecord{Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{
		truncKV("short", "keep"),
		{Key: "list", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: []*commonpb.AnyValue{
			truncStr(strings.Repeat("é", 2000)),
		}}}}},
	}}}}}
	got, ok := fitLogRecord(rl, sl, lr, 1024)
	if !ok {
		t.Fatal("fitLogRecord refused the record")
	}
	kv := got.GetBody().GetKvlistValue().GetValues()
	nested := kv[1].GetValue().GetArrayValue().GetValues()[0].GetStringValue()
	if !utf8.ValidString(nested) || !strings.HasSuffix(nested, truncatedSuffix) {
		t.Errorf("nested value %q is not a valid cut", nested)
	}
	if kv[0].GetValue().GetStringValue() != "keep" {
		t.Error("short nested value changed")
	}
	if _, err := proto.Marshal(got); err != nil {
		t.Fatalf("fitted record does not marshal: %v", err)
	}
}

func TestFitTraceSpanCutsNameAndEventAttributes(t *testing.T) {
	t.Parallel()
	rs := &tracepb.ResourceSpans{Resource: &resourcepb.Resource{}}
	ss := &tracepb.ScopeSpans{Scope: &commonpb.InstrumentationScope{Name: "scope"}}
	sp := &tracepb.Span{
		Name:       strings.Repeat("n", 900),
		Attributes: []*commonpb.KeyValue{truncKV("gen_ai.conversation.id", strings.Repeat("c", 80))},
		Events: []*tracepb.Span_Event{{Name: "ev", Attributes: []*commonpb.KeyValue{
			{Key: "nested", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{
				truncKV("deep", strings.Repeat("d", 1500)),
			}}}}},
		}}},
	}
	got, ok := fitTraceSpan(rs, ss, sp, 1024)
	if !ok {
		t.Fatal("fitTraceSpan refused the span")
	}
	if n := singleSpanSize(rs, ss, got); n > 1024 {
		t.Errorf("fitted span envelope is %d bytes", n)
	}
	deep := got.Events[0].Attributes[0].GetValue().GetKvlistValue().GetValues()[0].GetValue().GetStringValue()
	if !strings.HasSuffix(deep, truncatedSuffix) {
		t.Error("largest event value was not cut first")
	}
	if truncAttr(got.Attributes, "gen_ai.conversation.id").GetStringValue() != strings.Repeat("c", 80) {
		t.Error("exempt gen_ai.conversation.id changed")
	}
	if !truncAttr(got.Attributes, semconv.TermaRecordTruncatedKey).GetBoolValue() {
		t.Error("terma.record.truncated not stamped on the span")
	}
	big := proto.CloneOf(sp)
	big.Name = strings.Repeat("n", 5000)
	got2, ok := fitTraceSpan(rs, ss, big, 1024)
	if !ok || !strings.HasSuffix(got2.Name, truncatedSuffix) || singleSpanSize(rs, ss, got2) > 1024 {
		t.Error("span name was not cut to fit")
	}
}

func TestFitIsDeterministic(t *testing.T) {
	t.Parallel()
	rl, sl := truncEnvelope()
	lr := &logspb.LogRecord{Attributes: []*commonpb.KeyValue{
		truncKV("a", strings.Repeat("x", 900)),
		truncKV("b", strings.Repeat("y", 900)),
		truncKV("a", strings.Repeat("z", 900)),
	}}
	first, ok := fitLogRecord(rl, sl, lr, 1024)
	if !ok {
		t.Fatal("fitLogRecord refused the record")
	}
	want, _ := proto.MarshalOptions{Deterministic: true}.Marshal(first)
	for range 20 {
		again, _ := fitLogRecord(rl, sl, lr, 1024)
		got, _ := proto.MarshalOptions{Deterministic: true}.Marshal(again)
		if string(got) != string(want) {
			t.Fatal("fitLogRecord is not deterministic")
		}
	}
}

func TestChunkWriterDropsUnshrinkableRecordAndKeepsOthers(t *testing.T) {
	t.Parallel()
	attrs := make([]*commonpb.KeyValue, 0, 400)
	for i := range 400 {
		attrs = append(attrs, truncKV(fmt.Sprintf("k%03d", i), "v"))
	}
	small := &logspb.LogRecord{Body: truncStr("small")}
	batch := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  &resourcepb.Resource{},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{small, {Attributes: attrs}, proto.CloneOf(small)}}},
	}}}
	var chunks []Chunk
	var reasons []string
	w := NewChunkWriter(1024, func(ch Chunk) error { chunks = append(chunks, ch); return nil })
	w.OnRecordDropped(func(reason string) { reasons = append(reasons, reason) })
	if err := w.Add(batch); err != nil {
		t.Fatalf("Add = %v, want the unshrinkable record dropped", err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	records := 0
	for _, ch := range chunks {
		records += ch.Records
	}
	if records != 2 || w.Dropped() != 1 || len(reasons) != 1 || reasons[0] != SkipRecordTooLarge {
		t.Errorf("records = %d, dropped = %d, reasons = %v; want 2 kept and one record_too_large drop", records, w.Dropped(), reasons)
	}
}

func TestChunkWriterLeavesRecordsUnderLimitByteIdentical(t *testing.T) {
	t.Parallel()
	batch := chunkTestBatch("one", strings.Repeat("m", 600), "three")
	want := proto.CloneOf(batch)
	var chunks []Chunk
	w := NewChunkWriter(0, func(ch Chunk) error { chunks = append(chunks, ch); return nil })
	if err := w.Add(batch); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	var got []*logspb.LogRecord
	for _, ch := range chunks {
		var msg logspb.LogsData
		if err := proto.Unmarshal(ch.Body, &msg); err != nil {
			t.Fatal(err)
		}
		for _, rl := range msg.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				got = append(got, sl.LogRecords...)
			}
		}
	}
	var wantRecs []*logspb.LogRecord
	for _, rl := range want.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			wantRecs = append(wantRecs, sl.LogRecords...)
		}
	}
	if len(got) != len(wantRecs) {
		t.Fatalf("got %d records, want %d", len(got), len(wantRecs))
	}
	for i := range got {
		if !proto.Equal(got[i], wantRecs[i]) {
			t.Errorf("record %d changed", i)
		}
		if truncAttr(got[i].Attributes, semconv.TermaRecordTruncatedKey) != nil {
			t.Errorf("record %d stamped truncated", i)
		}
	}
}

func TestPrepareOwnedSegmentMatchesClonedPreparation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	seg := makeNativeSegment("claude", "s-own", "/work/a", "hello", now.Add(-time.Hour))
	stamp := relay.StampOptions{Version: "test", ProjectID: "project-a"}
	want, wantN := prepareSegmentForUpload(seg, nil, config.Policy{}, stamp, time.Time{})
	owned := seg
	owned.NativeLogs = proto.CloneOf(seg.NativeLogs)
	got, gotN := prepareOwnedSegment(owned, nil, config.Policy{}, stamp, time.Time{})
	if gotN != wantN || !proto.Equal(got.Logs, want.Logs) || !proto.Equal(got.Traces, want.Traces) {
		t.Fatalf("owned preparation differs: %d vs %d records", gotN, wantN)
	}
}
