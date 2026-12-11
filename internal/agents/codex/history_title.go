package codex

import (
	"cmp"
	"context"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (p *codexHistoryParser) setTitleReader(ctx context.Context) {
	p.readTitle = func() (threadTitle, bool) {
		readCtx, cancel := context.WithTimeout(ctx, codexCaptureTimeout)
		defer cancel()
		title, found, err := readThreadTitle(readCtx, p.sessionID)
		if err != nil || !found {
			return threadTitle{}, false
		}
		return title, true
	}
}

func (p *codexHistoryParser) finish() error {
	if err := p.flushPendingCompaction(); err != nil {
		return err
	}
	p.emitHistoryTitle()
	return p.flushSegmentWithReset(true)
}

func (p *codexHistoryParser) emitHistoryTitle() {
	if !p.includeSupplemental || !p.emittedAny || p.multiCwd || p.cwd == "" || p.readTitle == nil || p.sessionID == "" {
		return
	}
	title, found := p.readTitle()
	if !found {
		return
	}
	if p.segCwd == "" {
		p.segCwd = p.cwd
	}
	if p.scanOnly {
		p.addSupplement(nil)
		return
	}
	at := title.UpdatedAt
	if at.IsZero() {
		at = p.metaTime
	}
	var nanos uint64
	if !at.IsZero() && at.UnixNano() > 0 {
		nanos = uint64(at.UnixNano())
	}
	attrs := []*commonpb.KeyValue{
		cStrKV(semconv.SessionIDKey, p.sessionID),
		cStrKV(semconv.GenAIMainAgentNameKey, codexTool),
		cStrKV(semconv.TermaEvidenceSourceKey, cmp.Or(title.Source, sourceCodexSessionIndex)),
		cStrKV(semconv.TermaSessionTitleKey, truncateRunes(title.Name, codexTitleMaxText)),
		cBoolKV(semconv.TermaSessionHistoricalKey, true),
	}
	p.addSupplement(&logspb.LogRecord{
		TimeUnixNano:         nanos,
		ObservedTimeUnixNano: nanos,
		EventName:            semconv.TermaSessionTitleEvent,
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: semconv.TermaSessionTitleEvent}},
		Attributes:           attrs,
	})
}
