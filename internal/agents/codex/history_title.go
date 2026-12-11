package codex

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/sqliteread"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	codexMaxCachedIndexes  = 8
	codexMaxCachedStateDBs = 16
)

var codexSnapshotMaxRows = 16384

type codexIndexSnapshot struct {
	titles    map[string]threadTitle
	truncated bool
}

type codexStateDBRow struct {
	named    threadTitle
	fallback threadTitle
}

type codexStateDBSnapshot struct {
	rows      map[string]codexStateDBRow
	truncated bool
}

var (
	codexIndexCache = sqliteread.NewSnapshotCache[codexIndexSnapshot](codexMaxCachedIndexes)
	codexStateCache = sqliteread.NewSnapshotCache[codexStateDBSnapshot](codexMaxCachedStateDBs)
)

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
		readStateDB: readSingleStateDBRowCached,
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

func readSingleStateDBRowCached(ctx context.Context, dbPath, threadID string) (named, fallback threadTitle, rowFound bool, err error) {
	snap, exists, err := codexStateCache.GetOrLoad(ctx, dbPath, true, func(loadCtx context.Context) (codexStateDBSnapshot, error) {
		return loadStateDBTitleSnapshot(loadCtx, dbPath)
	})
	if err != nil || !exists {
		return threadTitle{}, threadTitle{}, false, err
	}
	if row, found := snap.rows[threadID]; found {
		return row.named, row.fallback, true, nil
	}
	if snap.truncated {
		return readSingleStateDBTitle(ctx, dbPath, threadID)
	}
	return threadTitle{}, threadTitle{}, false, nil
}

func loadStateDBTitleSnapshot(ctx context.Context, dbPath string) (codexStateDBSnapshot, error) {
	var snap codexStateDBSnapshot
	err := sqliteread.ReadRetry(ctx, dbPath, codexStateDBRetry, codexStateDBWait, func(tx *sql.Tx) error {
		var qerr error
		snap.rows, snap.truncated, qerr = queryAllCodexStateDBTitles(ctx, tx)
		return qerr
	})
	if err != nil {
		return codexStateDBSnapshot{}, err
	}
	return snap, nil
}

func queryAllCodexStateDBTitles(ctx context.Context, tx *sql.Tx) (map[string]codexStateDBRow, bool, error) {
	cols, err := codexThreadsColumns(ctx, tx)
	if err != nil {
		return nil, false, err
	}
	if !cols["id"] || (!cols["name"] && !cols["title"]) {
		return nil, false, nil
	}
	nameExpr, titleExpr, updatedSExpr, updatedMSExpr := codexThreadsSelectExprs(cols)
	query := fmt.Sprintf("SELECT id, %s, %s, %s, %s FROM threads%s LIMIT ?",
		nameExpr, titleExpr, updatedSExpr, updatedMSExpr, codexThreadsOrderBy(cols))
	rows, err := tx.QueryContext(ctx, query, codexSnapshotMaxRows+1)
	if err != nil {
		return nil, false, err
	}
	out := map[string]codexStateDBRow{}
	count := 0
	truncated := false
	for rows.Next() {
		count++
		if count > codexSnapshotMaxRows {
			truncated = true
			break
		}
		var (
			id, rawName, rawTitle sql.NullString
			updatedS, updatedMS   sql.NullInt64
		)
		if err := rows.Scan(&id, &rawName, &rawTitle, &updatedS, &updatedMS); err != nil {
			_ = rows.Close()
			return nil, false, err
		}
		if id.String == "" {
			continue
		}
		named, fallback := buildCodexStateDBTitles(rawName, rawTitle, updatedS, updatedMS)
		out[id.String] = codexStateDBRow{named: named, fallback: fallback}
	}
	return out, truncated, sqliteread.CloseRows(rows)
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
