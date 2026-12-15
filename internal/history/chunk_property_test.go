package history

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func propHasHistoricalTrue(attrs []*commonpb.KeyValue) bool {
	n := 0
	for _, kv := range attrs {
		if kv.GetKey() != semconv.TermaSessionHistoricalKey {
			continue
		}
		n++
		if b, ok := kv.GetValue().GetValue().(*commonpb.AnyValue_BoolValue); !ok || !b.BoolValue {
			return false
		}
	}
	return n == 1
}

func propHistoricalNoise(rng *rand.Rand, attrs []*commonpb.KeyValue) []*commonpb.KeyValue {
	values := []*commonpb.AnyValue{
		{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}},
		{Value: &commonpb.AnyValue_BoolValue{BoolValue: false}},
		{Value: &commonpb.AnyValue_StringValue{StringValue: "nope"}},
		{Value: &commonpb.AnyValue_IntValue{IntValue: 0}},
		nil,
	}
	for range rng.IntN(4) {
		kv := &commonpb.KeyValue{Key: semconv.TermaSessionHistoricalKey, Value: proto.CloneOf(values[rng.IntN(len(values))])}
		attrs = slices.Insert(attrs, rng.IntN(len(attrs)+1), kv)
	}
	return attrs
}

func propSeqAttr(attrs []*commonpb.KeyValue) string {
	for _, kv := range attrs {
		if kv.GetKey() == "seq.id" {
			return kv.GetValue().GetStringValue()
		}
	}
	return ""
}

func propMakeLogsBatch(rng *rand.Rand, startSeq int, maxPayload int) (*logspb.LogsData, []string) {
	out := &logspb.LogsData{}
	var ids []string
	seq := startSeq
	nRes := 1 + rng.IntN(3)
	for r := range nRes {
		rl := &logspb.ResourceLogs{
			Resource: &resourcepb.Resource{Attributes: propHistoricalNoise(rng, []*commonpb.KeyValue{
				{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprintf("svc-%d", r)}}},
			})},
			SchemaUrl: "https://schema.example/logs",
		}
		nScopes := 1 + rng.IntN(3)
		for sc := range nScopes {
			sl := &logspb.ScopeLogs{
				Scope:     &commonpb.InstrumentationScope{Name: fmt.Sprintf("scope-%d", sc)},
				SchemaUrl: "https://schema.example/scope",
			}
			nRecs := rng.IntN(6)
			for range nRecs {
				id := fmt.Sprintf("L%06d", seq)
				seq++
				ids = append(ids, id)
				padLen := rng.IntN(maxPayload + 1)
				sl.LogRecords = append(sl.LogRecords, &logspb.LogRecord{
					TimeUnixNano: uint64(time.Date(2026, 12, 1, 0, 0, seq, 0, time.UTC).UnixNano()),
					Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.Repeat("a", padLen)}},
					Attributes: propHistoricalNoise(rng, []*commonpb.KeyValue{
						{Key: "seq.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: id}}},
						{Key: "session.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "s-hist"}}},
					}),
				})
			}
			rl.ScopeLogs = append(rl.ScopeLogs, sl)
		}
		out.ResourceLogs = append(out.ResourceLogs, rl)
	}
	return out, ids
}

func propMakeTracesBatch(rng *rand.Rand, startSeq int, maxPayload int) (*tracepb.TracesData, []string) {
	out := &tracepb.TracesData{}
	var ids []string
	seq := startSeq
	nRes := 1 + rng.IntN(3)
	for r := range nRes {
		rs := &tracepb.ResourceSpans{
			Resource: &resourcepb.Resource{Attributes: propHistoricalNoise(rng, []*commonpb.KeyValue{
				{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprintf("tsvc-%d", r)}}},
			})},
			SchemaUrl: "https://schema.example/traces",
		}
		nScopes := 1 + rng.IntN(3)
		for sc := range nScopes {
			ss := &tracepb.ScopeSpans{
				Scope:     &commonpb.InstrumentationScope{Name: fmt.Sprintf("tscope-%d", sc)},
				SchemaUrl: "https://schema.example/tscope",
			}
			nSpans := rng.IntN(6)
			for range nSpans {
				id := fmt.Sprintf("T%06d", seq)
				seq++
				ids = append(ids, id)
				padLen := rng.IntN(maxPayload + 1)
				t0 := uint64(time.Date(2026, 12, 1, 0, 0, seq, 0, time.UTC).UnixNano())
				ss.Spans = append(ss.Spans, &tracepb.Span{
					TraceId:           []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, byte(seq)},
					SpanId:            []byte{1, 2, 3, 4, 5, 6, 7, byte(seq)},
					Name:              "span-" + id,
					StartTimeUnixNano: t0,
					EndTimeUnixNano:   t0 + 1000,
					Attributes: propHistoricalNoise(rng, []*commonpb.KeyValue{
						{Key: "seq.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: id}}},
						{Key: "session.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "s-hist"}}},
						{Key: "payload", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.Repeat("b", padLen)}}},
					}),
				})
			}
			rs.ScopeSpans = append(rs.ScopeSpans, ss)
		}
		out.ResourceSpans = append(out.ResourceSpans, rs)
	}
	return out, ids
}

func assertChunkLogsAndTraces(t *testing.T, chunks []Chunk, maxBytes int, wantLogIDs, wantTraceIDs []string, requireHistorical bool) {
	t.Helper()
	var gotLogIDs, gotTraceIDs []string
	effMax := maxBytes
	if effMax <= 0 {
		effMax = MaxRequestBytes
	}
	target := min(TargetChunkBytes, effMax)

	for i, ch := range chunks {
		if len(ch.Body) == 0 || ch.Records <= 0 {
			t.Fatalf("chunk %d empty: len=%d records=%d", i, len(ch.Body), ch.Records)
		}
		if len(ch.Body) > effMax {
			t.Fatalf("chunk %d (%s) is %d bytes, over maxBytes %d", i, ch.Path, len(ch.Body), effMax)
		}
		switch ch.Path {
		case otlpLogsPath:
			if ch.Records > 1 && len(ch.Body) > target {
				t.Fatalf("multi-record log chunk %d (%d records) is %d bytes, over target %d", i, ch.Records, len(ch.Body), target)
			}
			var msg logspb.LogsData
			if err := proto.Unmarshal(ch.Body, &msg); err != nil {
				t.Fatalf("chunk %d unmarshal logs: %v", i, err)
			}
			n := 0
			for _, rl := range msg.GetResourceLogs() {
				if requireHistorical && !propHasHistoricalTrue(rl.GetResource().GetAttributes()) {
					t.Fatalf("chunk %d log resource missing historical=true", i)
				}
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						if requireHistorical && !propHasHistoricalTrue(lr.GetAttributes()) {
							t.Fatalf("chunk %d log record missing historical=true", i)
						}
						gotLogIDs = append(gotLogIDs, propSeqAttr(lr.GetAttributes()))
						n++
					}
				}
			}
			if n != ch.Records {
				t.Fatalf("chunk %d reported %d log records, unmarshaled %d", i, ch.Records, n)
			}
		case otlpTracesPath:
			var msg tracepb.TracesData
			if err := proto.Unmarshal(ch.Body, &msg); err != nil {
				t.Fatalf("chunk %d unmarshal traces: %v", i, err)
			}
			n := 0
			for _, rs := range msg.GetResourceSpans() {
				if requireHistorical && !propHasHistoricalTrue(rs.GetResource().GetAttributes()) {
					t.Fatalf("chunk %d trace resource missing historical=true", i)
				}
				for _, ss := range rs.GetScopeSpans() {
					for _, sp := range ss.GetSpans() {
						if requireHistorical && !propHasHistoricalTrue(sp.GetAttributes()) {
							t.Fatalf("chunk %d span missing historical=true", i)
						}
						gotTraceIDs = append(gotTraceIDs, propSeqAttr(sp.GetAttributes()))
						n++
					}
				}
			}
			if n != ch.Records {
				t.Fatalf("chunk %d reported %d spans, unmarshaled %d", i, ch.Records, n)
			}
		default:
			t.Fatalf("chunk %d unexpected path %q", i, ch.Path)
		}
	}
	if !slices.Equal(gotLogIDs, wantLogIDs) {
		t.Fatalf("log order/conservation mismatch: got %d (%v), want %d (%v)", len(gotLogIDs), gotLogIDs, len(wantLogIDs), wantLogIDs)
	}
	if !slices.Equal(gotTraceIDs, wantTraceIDs) {
		t.Fatalf("trace order/conservation mismatch: got %d (%v), want %d (%v)", len(gotTraceIDs), gotTraceIDs, len(wantTraceIDs), wantTraceIDs)
	}
}

func TestChunkWriterConservationByteCapAndHistoricalProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x4348554e, 0x2468ace013579bdf))
	caps := []int{768, 1024, 2048, 8192, TargetChunkBytes + 4096}
	stamp := relay.StampOptions{
		ProjectID: "proj-1",
		Version:   "0.0.1-test",
		UserID:    "user-1",
		Checkout:  relay.CheckoutInfo{Origin: "github.com/acme/app", Branch: "main"},
	}
	pol := config.Policy{IncludePrompts: true, IncludeToolContent: true}

	for iter := range 100 {
		maxBytes := caps[iter%len(caps)]
		maxPayload := min(180, maxBytes/6)
		var chunks []Chunk
		w := NewChunkWriter(maxBytes, func(ch Chunk) error {
			chunks = append(chunks, ch)
			return nil
		})
		var wantLogs, wantTraces []string
		logSeq, traceSeq := 0, 0
		batches := 1 + rng.IntN(5)

		for range batches {
			lb, lids := propMakeLogsBatch(rng, logSeq, maxPayload)
			logSeq += len(lids)
			tb, tids := propMakeTracesBatch(rng, traceSeq, maxPayload)
			traceSeq += len(tids)

			seg := agents.HistorySegment{NativeLogs: lb, NativeTraces: tb}
			origLogs := proto.CloneOf(lb)
			origTraces := proto.CloneOf(tb)
			prepared, total := PrepareSegment(seg, nil, pol, stamp)
			if !proto.Equal(origLogs, lb) || !proto.Equal(origTraces, tb) {
				t.Fatalf("iter %d: PrepareSegment mutated input segment", iter)
			}
			if total != len(lids)+len(tids) {
				t.Fatalf("iter %d: PrepareSegment count=%d, want %d", iter, total, len(lids)+len(tids))
			}
			wantLogs = append(wantLogs, lids...)
			wantTraces = append(wantTraces, tids...)
			if err := w.AddPrepared(prepared); err != nil {
				t.Fatalf("iter %d maxBytes=%d: AddPrepared: %v", iter, maxBytes, err)
			}
		}
		if err := w.Flush(); err != nil {
			t.Fatalf("iter %d: Flush: %v", iter, err)
		}
		assertChunkLogsAndTraces(t, chunks, maxBytes, wantLogs, wantTraces, true)
	}
}

func TestChunkWriterFitsOversizedSingleRecordOrSpanProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x4f564552, 0x9999888877776666))
	for iter := range 40 {
		maxBytes := 256 + rng.IntN(1024)
		bigLog := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
				Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.Repeat("x", maxBytes+32)}},
			}}}},
		}}}
		var logChunks []Chunk
		wLog := NewChunkWriter(maxBytes, func(ch Chunk) error { logChunks = append(logChunks, ch); return nil })
		if err := wLog.Add(bigLog); err != nil {
			t.Fatalf("iter %d: oversized log returned %v, want it cut to fit", iter, err)
		}
		if err := wLog.Flush(); err != nil {
			t.Fatal(err)
		}
		if len(logChunks) != 1 || logChunks[0].Records != 1 || len(logChunks[0].Body) > maxBytes {
			t.Fatalf("iter %d: log chunks = %d, want one chunk of one record within %d bytes", iter, len(logChunks), maxBytes)
		}

		bigTrace := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				Name: strings.Repeat("y", maxBytes+32),
			}}}},
		}}}
		var traceChunks []Chunk
		wTrace := NewChunkWriter(maxBytes, func(ch Chunk) error { traceChunks = append(traceChunks, ch); return nil })
		if err := wTrace.AddTraces(bigTrace); err != nil {
			t.Fatalf("iter %d: oversized span returned %v, want it cut to fit", iter, err)
		}
		if err := wTrace.Flush(); err != nil {
			t.Fatal(err)
		}
		if len(traceChunks) != 1 || traceChunks[0].Records != 1 || len(traceChunks[0].Body) > maxBytes {
			t.Fatalf("iter %d: trace chunks = %d, want one chunk of one span within %d bytes", iter, len(traceChunks), maxBytes)
		}
	}
}

func FuzzChunkWriterLogsAndTraces(f *testing.F) {
	f.Add([]byte{10, 20, 30, 40}, uint16(512), uint8(2))
	f.Add([]byte{0, 128, 64, 255, 1, 2, 3}, uint16(384), uint8(4))
	f.Add([]byte{50, 50, 50, 50, 50, 50, 50, 50}, uint16(700), uint8(8))
	f.Add([]byte{3, 7, 11, 15, 35, 99, 131, 255}, uint16(900), uint8(3))

	f.Fuzz(func(t *testing.T, sizes []byte, rawMax uint16, groupMod uint8) {
		if len(sizes) > 48 {
			sizes = sizes[:48]
		}
		maxBytes := 512 + int(rawMax%4096)
		groupSize := 1 + int(groupMod%8)
		var chunks []Chunk
		w := NewChunkWriter(maxBytes, func(ch Chunk) error {
			chunks = append(chunks, ch)
			return nil
		})
		logs := &logspb.LogsData{}
		traces := &tracepb.TracesData{}
		var wantLogs, wantTraces []string
		var curSL *logspb.ScopeLogs
		var curSS *tracepb.ScopeSpans

		hist := func(sz byte, attrs []*commonpb.KeyValue) []*commonpb.KeyValue {
			values := []*commonpb.AnyValue{
				{Value: &commonpb.AnyValue_BoolValue{BoolValue: sz&4 != 0}},
				{Value: &commonpb.AnyValue_StringValue{StringValue: "nope"}},
				{Value: &commonpb.AnyValue_BoolValue{BoolValue: false}},
				nil,
			}
			for j := range int(sz & 3) {
				kv := &commonpb.KeyValue{Key: semconv.TermaSessionHistoricalKey, Value: proto.CloneOf(values[(int(sz>>3)+j)%len(values)])}
				attrs = slices.Insert(attrs, (int(sz>>5)+j)%(len(attrs)+1), kv)
			}
			return attrs
		}
		for i, sz := range sizes {
			pad := int(sz)
			id := fmt.Sprintf("F%03d", i)
			if i%2 == 0 {
				wantLogs = append(wantLogs, id)
				if curSL == nil || len(curSL.LogRecords) >= groupSize {
					curSL = &logspb.ScopeLogs{}
					logs.ResourceLogs = append(logs.ResourceLogs, &logspb.ResourceLogs{
						Resource:  &resourcepb.Resource{Attributes: hist(sz>>1, nil)},
						ScopeLogs: []*logspb.ScopeLogs{curSL},
					})
				}
				curSL.LogRecords = append(curSL.LogRecords, &logspb.LogRecord{
					Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.Repeat("l", pad)}},
					Attributes: hist(sz, []*commonpb.KeyValue{
						{Key: "seq.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: id}}},
					}),
				})
			} else {
				wantTraces = append(wantTraces, id)
				if curSS == nil || len(curSS.Spans) >= groupSize {
					curSS = &tracepb.ScopeSpans{}
					traces.ResourceSpans = append(traces.ResourceSpans, &tracepb.ResourceSpans{
						Resource:   &resourcepb.Resource{Attributes: hist(sz>>1, nil)},
						ScopeSpans: []*tracepb.ScopeSpans{curSS},
					})
				}
				curSS.Spans = append(curSS.Spans, &tracepb.Span{
					Name: "s-" + id,
					Attributes: hist(sz, []*commonpb.KeyValue{
						{Key: "seq.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: id}}},
						{Key: "data", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.Repeat("t", pad)}}},
					}),
				})
			}
		}
		ensureHistorical(logs)
		ensureHistoricalTraces(traces)
		if err := w.Add(logs); err != nil {
			t.Fatalf("Add: %v", err)
		}
		if err := w.AddTraces(traces); err != nil {
			t.Fatalf("AddTraces: %v", err)
		}
		if err := w.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		assertChunkLogsAndTraces(t, chunks, maxBytes, wantLogs, wantTraces, true)
	})
}
