package codex

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sqliteread"
)

const codexMaxCachedIndexes = 8

var codexSnapshotMaxRows = 16384

type codexIndexSnapshot struct {
	titles    map[string]threadTitle
	truncated bool
}

var codexIndexCache = sqliteread.NewSnapshotCache[codexIndexSnapshot](codexMaxCachedIndexes)

func (p *codexHistoryParser) setTitleReader(ctx context.Context) {
	p.readTitle = func() (threadTitle, bool) {
		readCtx, cancel := context.WithTimeout(ctx, codexCaptureTimeout)
		defer cancel()
		title, found, err := readThreadTitleCached(readCtx, p.sessionID)
		if err != nil || !found {
			return threadTitle{}, false
		}
		return title, true
	}
}

func readThreadTitleCached(ctx context.Context, threadID string) (threadTitle, bool, error) {
	return readThreadTitleWith(ctx, threadID, codexTitleReaders{
		readIndex:   readSessionIndexTitleCached,
		readStateDB: readSingleStateDBTitle,
		readT3:      t3state.ReadTitleCached,
	})
}

func readSessionIndexTitleCached(ctx context.Context, home, threadID string) (threadTitle, bool, error) {
	indexPath := filepath.Join(home, codexSessionIndex)
	snap, exists, err := codexIndexCache.GetOrLoad(ctx, indexPath, false, func(loadCtx context.Context) (codexIndexSnapshot, error) {
		return loadAllSessionIndexTitles(loadCtx, indexPath)
	})
	if err != nil || !exists {
		return threadTitle{}, false, err
	}
	if title, found := snap.titles[threadID]; found {
		return title, true, nil
	}
	if snap.truncated {
		return readSessionIndexTitle(ctx, home, threadID)
	}
	return threadTitle{}, false, nil
}

func loadAllSessionIndexTitles(ctx context.Context, indexPath string) (codexIndexSnapshot, error) {
	f, err := openRegularEvidenceFile(indexPath)
	if err != nil {
		return codexIndexSnapshot{}, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]threadTitle{}
	truncated := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if ctx.Err() != nil {
			return codexIndexSnapshot{}, ctx.Err()
		}
		var rec struct {
			ID         string    `json:"id"`
			ThreadName string    `json:"thread_name"`
			UpdatedAt  time.Time `json:"updated_at"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.ID == "" {
			continue
		}
		name := hookrun.TruncateBytes(strings.TrimSpace(rec.ThreadName), codexTitleMaxText)
		if name == "" {
			continue
		}
		prev, exists := out[rec.ID]
		if exists && rec.UpdatedAt.Before(prev.UpdatedAt) {
			continue
		}
		if !exists && len(out) >= codexSnapshotMaxRows {
			truncated = true
			continue
		}
		out[rec.ID] = threadTitle{Name: name, Source: sourceCodexSessionIndex, UpdatedAt: rec.UpdatedAt}
	}
	return codexIndexSnapshot{titles: out, truncated: truncated}, sc.Err()
}

func (p *codexHistoryParser) finish() error {
	if err := p.flushPendingCompaction(); err != nil {
		return err
	}
	if len(p.pendingCalls) > 0 && p.onLoss != nil {
		p.onLoss()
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
	if p.onLoss != nil {
		p.onLoss()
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
		cStrKV(semconv.TermaSessionTitleKey, hookrun.TruncateBytes(title.Name, codexTitleMaxText)),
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
