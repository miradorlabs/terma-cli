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

	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func ensureHistoricalTraces(msg *tracepb.TracesData) {
	for _, rs := range msg.GetResourceSpans() {
		if rs.Resource == nil {
			rs.Resource = &resourcepb.Resource{}
		}
		rs.Resource.Attributes = setHistoricalAttr(rs.Resource.Attributes)
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				sp.Attributes = setHistoricalAttr(sp.Attributes)
			}
		}
	}
}

func countTraces(msg *tracepb.TracesData) int {
	n := 0
	for _, rs := range msg.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			n += len(ss.GetSpans())
		}
	}
	return n
}

func filterSupplementalLogs(msg *logspb.LogsData, prompts, toolContent bool) {
	consent := func() bool { return true }
	var keptRL []*logspb.ResourceLogs
	for _, rl := range msg.GetResourceLogs() {
		var keptSL []*logspb.ScopeLogs
		for _, sl := range rl.GetScopeLogs() {
			var keptLR []*logspb.LogRecord
			for _, lr := range sl.GetLogRecords() {
				rule := delivery.ClassifyEventContent(lr.GetEventName(), prompts, toolContent, consent)
				if !rule.Keep {
					continue
				}
				strip := rule.StripKeys
				if lr.GetEventName() == semconv.TermaSkillLoadedEvent {
					var src string
					for _, kv := range lr.GetAttributes() {
						if kv.GetKey() == semconv.TermaSkillSourceKey {
							src = kv.GetValue().GetStringValue()
							break
						}
					}
					if !delivery.StripSkillName(src, prompts, toolContent) {
						strip = slices.DeleteFunc(slices.Clone(strip), func(k string) bool { return k == semconv.TermaSkillNameKey })
					}
				}
				if len(strip) > 0 {
					lr.Attributes = slices.DeleteFunc(lr.Attributes, func(kv *commonpb.KeyValue) bool {
						return slices.Contains(strip, kv.GetKey())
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

func TrimTracesAfter(msg *tracepb.TracesData, maxRecordTime time.Time) int {
	if msg == nil {
		return 0
	}
	if maxRecordTime.IsZero() {
		return countTraces(msg)
	}
	kept := 0
	var keptRS []*tracepb.ResourceSpans
	for _, rs := range msg.GetResourceSpans() {
		var keptSS []*tracepb.ScopeSpans
		for _, ss := range rs.GetScopeSpans() {
			var keptSpans []*tracepb.Span
			for _, sp := range ss.GetSpans() {
				start := spanStartTime(sp)
				end := spanEndTime(sp)
				if (!start.IsZero() && start.After(maxRecordTime)) || (!end.IsZero() && end.After(maxRecordTime)) {
					continue
				}
				keptSpans = append(keptSpans, sp)
				kept++
			}
			if len(keptSpans) > 0 {
				ss.Spans = keptSpans
				keptSS = append(keptSS, ss)
			}
		}
		if len(keptSS) > 0 {
			rs.ScopeSpans = keptSS
			keptRS = append(keptRS, rs)
		}
	}
	msg.ResourceSpans = keptRS
	return kept
}

func spanStartTime(sp *tracepb.Span) time.Time {
	if ns := sp.GetStartTimeUnixNano(); ns > 0 {
		return time.Unix(0, int64(ns)).UTC()
	}
	return time.Time{}
}

func spanEndTime(sp *tracepb.Span) time.Time {
	if ns := sp.GetEndTimeUnixNano(); ns > 0 {
		return time.Unix(0, int64(ns)).UTC()
	}
	return time.Time{}
}

func (w *ChunkWriter) AddTraces(batch *tracepb.TracesData) error {
	if batch == nil {
		return nil
	}
	if w.traces == nil {
		w.traces = newTraceChunker(w.maxBytes, w.target, w.onChunk)
		w.traces.drop = w.dropRecord
	}
	return w.traces.add(batch)
}

func (w *ChunkWriter) AddPrepared(seg PreparedSegment) error {
	if seg.Traces != nil {
		if err := w.AddTraces(seg.Traces); err != nil {
			return err
		}
	}
	if seg.Logs != nil {
		if err := w.Add(seg.Logs); err != nil {
			return err
		}
	}
	return nil
}

type traceChunker struct {
	maxBytes  int
	target    int
	onChunk   func(Chunk) error
	cur       *tracepb.TracesData
	curSpans  int
	estBytes  int
	drop      func()
	truncated bool
}

func singleSpanSize(rs *tracepb.ResourceSpans, ss *tracepb.ScopeSpans, sp *tracepb.Span) int {
	return proto.Size(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   rs.GetResource(),
		SchemaUrl:  rs.GetSchemaUrl(),
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: ss.GetScope(), SchemaUrl: ss.GetSchemaUrl(), Spans: []*tracepb.Span{sp}}},
	}}})
}

func newTraceChunker(maxBytes, target int, onChunk func(Chunk) error) *traceChunker {
	return &traceChunker{
		maxBytes: maxBytes,
		target:   target,
		onChunk:  onChunk,
		cur:      &tracepb.TracesData{},
	}
}

func (c *traceChunker) add(batch *tracepb.TracesData) error {
	for _, rs := range batch.GetResourceSpans() {
		resOverhead := proto.Size(rs.Resource) + len(rs.SchemaUrl) + 32
		for _, ss := range rs.GetScopeSpans() {
			if len(ss.GetSpans()) == 0 {
				continue
			}
			scopeWire := proto.Size(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: rs.Resource, ScopeSpans: []*tracepb.ScopeSpans{ss}, SchemaUrl: rs.SchemaUrl}}})
			if c.curSpans > 0 && (scopeWire > c.target || c.estBytes+scopeWire > c.target) {
				if err := c.flush(); err != nil {
					return err
				}
			}
			if scopeWire <= c.maxBytes {
				c.cur.ResourceSpans = append(c.cur.ResourceSpans, &tracepb.ResourceSpans{
					Resource:   proto.CloneOf(rs.Resource),
					ScopeSpans: []*tracepb.ScopeSpans{proto.CloneOf(ss)},
					SchemaUrl:  rs.SchemaUrl,
				})
				c.curSpans += len(ss.GetSpans())
				c.estBytes += scopeWire
				continue
			}
			scopeOverhead := resOverhead + proto.Size(ss.Scope) + len(ss.SchemaUrl) + 32
			var activeSS *tracepb.ScopeSpans
			openScope := func() {
				activeSS = &tracepb.ScopeSpans{Scope: proto.CloneOf(ss.Scope), SchemaUrl: ss.SchemaUrl}
				c.cur.ResourceSpans = append(c.cur.ResourceSpans, &tracepb.ResourceSpans{
					Resource:   proto.CloneOf(rs.Resource),
					ScopeSpans: []*tracepb.ScopeSpans{activeSS},
					SchemaUrl:  rs.SchemaUrl,
				})
				c.estBytes += scopeOverhead
			}
			for _, sp := range ss.GetSpans() {
				spanSize := proto.Size(sp) + 16
				if spanSize+scopeOverhead > c.maxBytes && singleSpanSize(rs, ss, sp) > c.maxBytes {
					fitted, ok := fitTraceSpan(rs, ss, sp, c.maxBytes)
					if !ok {
						if c.drop != nil {
							c.drop()
						}
						continue
					}
					c.truncated = true
					sp = fitted
					spanSize = proto.Size(sp) + 16
				}
				grow := spanSize
				if activeSS == nil {
					grow += scopeOverhead
				}
				if c.target < c.maxBytes && c.curSpans > 0 && c.estBytes+grow > c.target {
					if err := c.flush(); err != nil {
						return err
					}
					activeSS = nil
				}
				if activeSS == nil {
					openScope()
				}
				activeSS.Spans = append(activeSS.Spans, sp)
				c.estBytes += spanSize
				if c.estBytes <= c.maxBytes {
					c.curSpans++
					continue
				}
				if exact := proto.Size(c.cur); exact <= c.maxBytes {
					c.estBytes = exact
					c.curSpans++
					continue
				}
				activeSS.Spans = activeSS.Spans[:len(activeSS.Spans)-1]
				if len(activeSS.Spans) == 0 {
					c.cur.ResourceSpans = c.cur.ResourceSpans[:len(c.cur.ResourceSpans)-1]
				}
				if c.curSpans == 0 {
					return &PermanentError{
						Reason: fmt.Sprintf("single trace span exceeds %d-byte request limit", c.maxBytes),
					}
				}
				if err := c.flush(); err != nil {
					return err
				}
				openScope()
				activeSS.Spans = append(activeSS.Spans, sp)
				c.estBytes += spanSize
				if c.estBytes > c.maxBytes && proto.Size(c.cur) > c.maxBytes {
					return &PermanentError{
						Reason: fmt.Sprintf("single trace span exceeds %d-byte request limit", c.maxBytes),
					}
				}
				c.curSpans++
			}
		}
	}
	return nil
}

func (c *traceChunker) flush() error {
	if c.curSpans == 0 {
		return nil
	}
	wire, err := proto.Marshal(c.cur)
	if err != nil {
		return fmt.Errorf("marshal OTLP traces: %w", err)
	}
	if len(wire) > c.maxBytes {
		return &PermanentError{Reason: fmt.Sprintf("marshaled trace batch (%d bytes) exceeds %d-byte limit", len(wire), c.maxBytes)}
	}
	ch := Chunk{Path: otlpTracesPath, Body: wire, Records: c.curSpans}
	c.cur = &tracepb.TracesData{}
	c.curSpans = 0
	c.estBytes = 0
	return c.onChunk(ch)
}
