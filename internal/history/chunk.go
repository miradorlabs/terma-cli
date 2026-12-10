package history

import (
	"fmt"
	"slices"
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

const MaxRequestBytes = 3584 << 10

const TargetChunkBytes = 256 << 10

type Chunk struct {
	Path    string
	Body    []byte
	Records int
}

type PreparedSegment struct {
	Logs   *logspb.LogsData
	Traces *tracepb.TracesData
}

func (p PreparedSegment) Empty() bool {
	return p.Logs == nil && p.Traces == nil
}

func PrepareSegment(seg agents.HistorySegment, filter *relay.ContentFilter, pol config.Policy, stamp relay.StampOptions) (PreparedSegment, int) {
	return prepareSegment(seg, filter, pol, stamp, proto.CloneOf[*logspb.LogsData], proto.CloneOf[*tracepb.TracesData])
}

func ownLogs(m *logspb.LogsData) *logspb.LogsData         { return m }
func ownTraces(m *tracepb.TracesData) *tracepb.TracesData { return m }

func prepareSegment(seg agents.HistorySegment, filter *relay.ContentFilter, pol config.Policy, stamp relay.StampOptions, cloneLogs func(*logspb.LogsData) *logspb.LogsData, cloneTraces func(*tracepb.TracesData) *tracepb.TracesData) (PreparedSegment, int) {
	prompts, toolContent := pol.Content()
	stamp.IncludeToolContent = toolContent
	var out PreparedSegment
	total := 0

	if seg.NativeLogs != nil {
		native := cloneLogs(seg.NativeLogs)
		ensureHistorical(native)
		if filter != nil {
			filter.FilterLogs(native, prompts, toolContent)
		}
		relay.StampLogs(native, stamp)
		ensureHistorical(native)
		if n := countLogs(native); n > 0 {
			if out.Logs == nil {
				out.Logs = &logspb.LogsData{}
			}
			out.Logs.ResourceLogs = append(out.Logs.ResourceLogs, native.ResourceLogs...)
			total += n
		}
	}

	if seg.NativeTraces != nil {
		native := cloneTraces(seg.NativeTraces)
		ensureHistoricalTraces(native)
		if filter != nil {
			filter.FilterTraces(native, prompts, toolContent)
		}
		relay.StampTraces(native, stamp)
		ensureHistoricalTraces(native)
		if n := countTraces(native); n > 0 {
			out.Traces = native
			total += n
		}
	}

	if seg.SupplementalLogs != nil {
		supp := cloneLogs(seg.SupplementalLogs)
		filterSupplementalLogs(supp, prompts, toolContent)
		ensureHistorical(supp)
		stampSupplemental(supp, stamp)
		ensureHistorical(supp)
		if n := countLogs(supp); n > 0 {
			if out.Logs == nil {
				out.Logs = &logspb.LogsData{}
			}
			out.Logs.ResourceLogs = append(out.Logs.ResourceLogs, supp.ResourceLogs...)
			total += n
		}
	}

	if total == 0 {
		return PreparedSegment{}, 0
	}
	return out, total
}

func stampSupplemental(msg *logspb.LogsData, opts relay.StampOptions) {
	relay.StampLogs(msg, opts)
	var keptRL []*logspb.ResourceLogs
	for _, rl := range msg.GetResourceLogs() {
		if rl.Resource == nil {
			rl.Resource = &resourcepb.Resource{}
		}
		if opts.Version != "" {
			setAttr(rl.Resource, semconv.ServiceVersionKey, opts.Version)
		}
		setAttr(rl.Resource, semconv.TermaSchemaVersionKey, semconv.SchemaVersion)
		var keptSL []*logspb.ScopeLogs
		for _, sl := range rl.GetScopeLogs() {
			if sl.Scope != nil && opts.Version != "" {
				sl.Scope.Version = opts.Version
			}
			var keptLR []*logspb.LogRecord
			for _, lr := range sl.GetLogRecords() {
				if lr.GetEventName() == semconv.TermaFilesTouchedEvent {
					keptLR = append(keptLR, normalizeFilesTouched(lr, opts.Checkout)...)
					continue
				}
				if !opts.IncludeToolContent {
					lr.Attributes = slices.DeleteFunc(lr.Attributes, func(kv *commonpb.KeyValue) bool {
						return kv.GetKey() == semconv.TermaRepositoryRootKey ||
							kv.GetKey() == semconv.TermaWorkingDirectoryKey
					})
				}
				keptLR = append(keptLR, lr)
			}
			if len(keptLR) > 0 {
				sl.LogRecords = keptLR
				keptSL = append(keptSL, sl)
			}
		}
		if len(keptSL) > 0 {
			rl.ScopeLogs = keptSL
			keptRL = append(keptRL, rl)
		}
	}
	msg.ResourceLogs = keptRL
}

func setAttr(res *resourcepb.Resource, key, val string) {
	v := &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: val}}
	for _, kv := range res.Attributes {
		if kv.GetKey() == key {
			kv.Value = v
			return
		}
	}
	res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: key, Value: v})
}

func setHistoricalAttr(attrs []*commonpb.KeyValue) []*commonpb.KeyValue {
	boolTrue := &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}
	for _, kv := range attrs {
		if kv.GetKey() == semconv.TermaSessionHistoricalKey {
			kv.Value = boolTrue
			return attrs
		}
	}
	return append(attrs, &commonpb.KeyValue{Key: semconv.TermaSessionHistoricalKey, Value: boolTrue})
}

func ensureHistorical(msg *logspb.LogsData) {
	for _, rl := range msg.GetResourceLogs() {
		if rl.Resource == nil {
			rl.Resource = &resourcepb.Resource{}
		}
		rl.Resource.Attributes = setHistoricalAttr(rl.Resource.Attributes)
		for _, sl := range rl.GetScopeLogs() {
			for _, lr := range sl.GetLogRecords() {
				lr.Attributes = setHistoricalAttr(lr.Attributes)
			}
		}
	}
}

func countLogs(msg *logspb.LogsData) int {
	n := 0
	for _, rl := range msg.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			n += len(sl.GetLogRecords())
		}
	}
	return n
}

func prepareSegmentForUpload(seg agents.HistorySegment, filter *relay.ContentFilter, pol config.Policy, stamp relay.StampOptions, maxRecordTime time.Time) (PreparedSegment, int) {
	prepared, n := PrepareSegment(seg, filter, pol, stamp)
	return trimPreparedAfter(prepared, n, maxRecordTime)
}

func prepareOwnedSegment(seg agents.HistorySegment, filter *relay.ContentFilter, pol config.Policy, stamp relay.StampOptions, maxRecordTime time.Time) (PreparedSegment, int) {
	prepared, n := prepareSegment(seg, filter, pol, stamp, ownLogs, ownTraces)
	return trimPreparedAfter(prepared, n, maxRecordTime)
}

func trimPreparedAfter(prepared PreparedSegment, n int, maxRecordTime time.Time) (PreparedSegment, int) {
	if n == 0 || prepared.Empty() || maxRecordTime.IsZero() {
		return prepared, n
	}
	total := 0
	if prepared.Logs != nil {
		kept := TrimLogsAfter(prepared.Logs, maxRecordTime)
		if kept == 0 {
			prepared.Logs = nil
		}
		total += kept
	}
	if prepared.Traces != nil {
		kept := TrimTracesAfter(prepared.Traces, maxRecordTime)
		if kept == 0 {
			prepared.Traces = nil
		}
		total += kept
	}
	return prepared, total
}

func TrimLogsAfter(msg *logspb.LogsData, maxRecordTime time.Time) int {
	if msg == nil {
		return 0
	}
	if maxRecordTime.IsZero() {
		return countLogs(msg)
	}
	kept := 0
	var keptRL []*logspb.ResourceLogs
	for _, rl := range msg.GetResourceLogs() {
		var keptSL []*logspb.ScopeLogs
		for _, sl := range rl.GetScopeLogs() {
			var keptLR []*logspb.LogRecord
			for _, lr := range sl.GetLogRecords() {
				if t := logRecordTime(lr); !t.IsZero() && t.After(maxRecordTime) {
					continue
				}
				keptLR = append(keptLR, lr)
				kept++
			}
			if len(keptLR) > 0 {
				sl.LogRecords = keptLR
				keptSL = append(keptSL, sl)
			}
		}
		if len(keptSL) > 0 {
			rl.ScopeLogs = keptSL
			keptRL = append(keptRL, rl)
		}
	}
	msg.ResourceLogs = keptRL
	return kept
}

func logRecordTime(lr *logspb.LogRecord) time.Time {
	if ns := lr.GetTimeUnixNano(); ns > 0 {
		return time.Unix(0, int64(ns)).UTC()
	}
	if ns := lr.GetObservedTimeUnixNano(); ns > 0 {
		return time.Unix(0, int64(ns)).UTC()
	}
	return time.Time{}
}

type ChunkWriter struct {
	maxBytes   int
	target     int
	onChunk    func(Chunk) error
	cur        *logspb.LogsData
	curRecords int
	estBytes   int
	traces     *traceChunker
	onDropped  func(reason string)
	dropped    int
}

func (w *ChunkWriter) OnRecordDropped(fn func(reason string)) {
	w.onDropped = fn
}

func (w *ChunkWriter) Dropped() int {
	return w.dropped
}

func (w *ChunkWriter) dropRecord() {
	w.dropped++
	if w.onDropped != nil {
		w.onDropped(SkipRecordTooLarge)
	}
}

func singleLogSize(rl *logspb.ResourceLogs, sl *logspb.ScopeLogs, lr *logspb.LogRecord) int {
	return proto.Size(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  rl.GetResource(),
		SchemaUrl: rl.GetSchemaUrl(),
		ScopeLogs: []*logspb.ScopeLogs{{Scope: sl.GetScope(), SchemaUrl: sl.GetSchemaUrl(), LogRecords: []*logspb.LogRecord{lr}}},
	}}})
}

func NewChunkWriter(maxBytes int, onChunk func(Chunk) error) *ChunkWriter {
	return newChunkWriterTarget(maxBytes, TargetChunkBytes, onChunk)
}

func newChunkWriterTarget(maxBytes, targetBytes int, onChunk func(Chunk) error) *ChunkWriter {
	if maxBytes <= 0 {
		maxBytes = MaxRequestBytes
	}
	if targetBytes <= 0 {
		targetBytes = TargetChunkBytes
	}
	target := min(targetBytes, maxBytes)
	w := &ChunkWriter{
		maxBytes: maxBytes,
		target:   target,
		onChunk:  onChunk,
		cur:      &logspb.LogsData{},
	}
	w.traces = newTraceChunker(maxBytes, target, onChunk)
	w.traces.drop = w.dropRecord
	return w
}

func (w *ChunkWriter) Add(batch *logspb.LogsData) error {
	for _, rl := range batch.GetResourceLogs() {
		resOverhead := proto.Size(rl.Resource) + len(rl.SchemaUrl) + 32
		for _, sl := range rl.GetScopeLogs() {
			if len(sl.GetLogRecords()) == 0 {
				continue
			}
			scopeOverhead := resOverhead + proto.Size(sl.Scope) + len(sl.SchemaUrl) + 32
			var activeSL *logspb.ScopeLogs
			openScope := func() {
				activeSL = &logspb.ScopeLogs{Scope: proto.CloneOf(sl.Scope), SchemaUrl: sl.SchemaUrl}
				w.cur.ResourceLogs = append(w.cur.ResourceLogs, &logspb.ResourceLogs{
					Resource:  proto.CloneOf(rl.Resource),
					ScopeLogs: []*logspb.ScopeLogs{activeSL},
					SchemaUrl: rl.SchemaUrl,
				})
				w.estBytes += scopeOverhead
			}
			for _, lr := range sl.GetLogRecords() {
				recSize := proto.Size(lr) + 16
				if recSize+scopeOverhead > w.maxBytes && singleLogSize(rl, sl, lr) > w.maxBytes {
					fitted, ok := fitLogRecord(rl, sl, lr, w.maxBytes)
					if !ok {
						w.dropRecord()
						continue
					}
					lr = fitted
					recSize = proto.Size(lr) + 16
				}
				grow := recSize
				if activeSL == nil {
					grow += scopeOverhead
				}
				if w.target < w.maxBytes && w.curRecords > 0 && w.estBytes+grow > w.target {
					if err := w.flushLogs(); err != nil {
						return err
					}
					activeSL = nil
				}
				if activeSL == nil {
					openScope()
				}
				activeSL.LogRecords = append(activeSL.LogRecords, lr)
				w.estBytes += recSize
				if w.estBytes <= w.maxBytes {
					w.curRecords++
					continue
				}
				if exact := proto.Size(w.cur); exact <= w.maxBytes {
					w.estBytes = exact
					w.curRecords++
					continue
				}
				activeSL.LogRecords = activeSL.LogRecords[:len(activeSL.LogRecords)-1]
				if len(activeSL.LogRecords) == 0 {
					w.cur.ResourceLogs = w.cur.ResourceLogs[:len(w.cur.ResourceLogs)-1]
				}
				if w.curRecords == 0 {
					return &PermanentError{
						Reason: fmt.Sprintf("single log record exceeds %d-byte request limit", w.maxBytes),
					}
				}
				if err := w.flushLogs(); err != nil {
					return err
				}
				openScope()
				activeSL.LogRecords = append(activeSL.LogRecords, lr)
				w.estBytes += recSize
				if w.estBytes > w.maxBytes && proto.Size(w.cur) > w.maxBytes {
					return &PermanentError{
						Reason: fmt.Sprintf("single log record exceeds %d-byte request limit", w.maxBytes),
					}
				}
				w.curRecords++
			}
		}
	}
	return nil
}

func (w *ChunkWriter) Flush() error {
	if w.traces != nil {
		if err := w.traces.flush(); err != nil {
			return err
		}
	}
	return w.flushLogs()
}

func (w *ChunkWriter) flushLogs() error {
	if w.curRecords == 0 {
		return nil
	}
	wire, err := proto.Marshal(w.cur)
	if err != nil {
		return fmt.Errorf("marshal OTLP logs: %w", err)
	}
	if len(wire) > w.maxBytes {
		return &PermanentError{Reason: fmt.Sprintf("marshaled batch (%d bytes) exceeds %d-byte limit", len(wire), w.maxBytes)}
	}
	ch := Chunk{Path: otlpLogsPath, Body: wire, Records: w.curRecords}
	w.cur = &logspb.LogsData{}
	w.curRecords = 0
	w.estBytes = 0
	return w.onChunk(ch)
}
