package codex

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/sqliteread"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	codexSnapshotMaxRows = 16384
	codexMaxCachedPaths  = 4
)

type codexFileKey struct {
	size       int64
	modNano    int64
	walExists  bool
	walSize    int64
	walModNano int64
}

type codexIndexSnapshot struct {
	key    codexFileKey
	titles map[string]threadTitle
}

type codexStateDBRow struct {
	named    threadTitle
	fallback threadTitle
}

type codexStateDBSnapshot struct {
	key       codexFileKey
	rows      map[string]codexStateDBRow
	truncated bool
}

var (
	codexIndexCacheMu sync.Mutex
	codexIndexCache   = map[string]codexIndexSnapshot{}

	codexStateCacheMu sync.Mutex
	codexStateCache   = map[string]codexStateDBSnapshot{}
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
	if strings.TrimSpace(threadID) == "" {
		return threadTitle{}, false, nil
	}
	if err := ctx.Err(); err != nil {
		return threadTitle{}, false, err
	}
	home, err := codexHome()
	if err != nil {
		return threadTitle{}, false, err
	}
	idxTitle, idxFound, idxErr := readSessionIndexTitleCached(ctx, home, threadID)
	if idxFound {
		return idxTitle, true, nil
	}
	named, fallback, dbErr := readStateDBTitleCached(ctx, home, threadID)
	if named.Name != "" {
		return named, true, nil
	}
	t3Title, t3Found, t3Err := t3state.ReadTitleCached(ctx, t3state.DefaultDBPath(), threadID)
	if t3Err == nil && t3Found {
		return threadTitle{Name: t3Title.Text, Source: t3state.EvidenceSource, UpdatedAt: t3Title.UpdatedAt}, true, nil
	}
	if fallback.Name != "" {
		return fallback, true, nil
	}
	if err := ctx.Err(); err != nil {
		return threadTitle{}, false, err
	}
	if idxErr != nil {
		return threadTitle{}, false, idxErr
	}
	if dbErr != nil {
		return threadTitle{}, false, dbErr
	}
	if t3Err != nil {
		return threadTitle{}, false, t3Err
	}
	return threadTitle{}, false, nil
}

func statCodexFile(path string, checkWAL bool) (codexFileKey, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return codexFileKey{}, false, nil
	}
	if err != nil {
		return codexFileKey{}, false, err
	}
	key := codexFileKey{size: info.Size(), modNano: info.ModTime().UnixNano()}
	if checkWAL {
		if wal, err := os.Lstat(path + "-wal"); err == nil {
			key.walExists = true
			key.walSize = wal.Size()
			key.walModNano = wal.ModTime().UnixNano()
		}
	}
	return key, true, nil
}

func readSessionIndexTitleCached(ctx context.Context, home, threadID string) (threadTitle, bool, error) {
	indexPath := filepath.Join(home, codexSessionIndex)
	key, exists, err := statCodexFile(indexPath, false)
	if err != nil || !exists {
		return threadTitle{}, false, err
	}
	codexIndexCacheMu.Lock()
	snap, ok := codexIndexCache[indexPath]
	codexIndexCacheMu.Unlock()
	if !ok || snap.key != key {
		titles, err := loadAllSessionIndexTitles(ctx, indexPath)
		if errors.Is(err, fs.ErrNotExist) {
			return threadTitle{}, false, nil
		}
		if err != nil {
			return threadTitle{}, false, err
		}
		if freshKey, exists, statErr := statCodexFile(indexPath, false); statErr == nil && exists {
			key = freshKey
		}
		snap = codexIndexSnapshot{key: key, titles: titles}
		codexIndexCacheMu.Lock()
		if len(codexIndexCache) >= codexMaxCachedPaths {
			clear(codexIndexCache)
		}
		codexIndexCache[indexPath] = snap
		codexIndexCacheMu.Unlock()
	}
	title, found := snap.titles[threadID]
	return title, found, nil
}

func loadAllSessionIndexTitles(ctx context.Context, indexPath string) (map[string]threadTitle, error) {
	f, err := os.Open(indexPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]threadTitle{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var rec struct {
			ID         string    `json:"id"`
			ThreadName string    `json:"thread_name"`
			UpdatedAt  time.Time `json:"updated_at"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.ID == "" {
			continue
		}
		name := strings.TrimSpace(rec.ThreadName)
		if name == "" {
			continue
		}
		if prev, ok := out[rec.ID]; ok && rec.UpdatedAt.Before(prev.UpdatedAt) {
			continue
		}
		out[rec.ID] = threadTitle{Name: name, Source: sourceCodexSessionIndex, UpdatedAt: rec.UpdatedAt}
	}
	return out, sc.Err()
}

func readStateDBTitleCached(ctx context.Context, home, threadID string) (named, fallback threadTitle, err error) {
	paths := codexStateDBPaths(home)
	if len(paths) == 0 {
		return threadTitle{}, threadTitle{}, nil
	}
	var firstErr error
	for _, dbPath := range paths {
		row, found, readErr := readSingleStateDBRowCached(ctx, dbPath, threadID)
		if readErr != nil {
			if ctx.Err() != nil {
				return threadTitle{}, threadTitle{}, ctx.Err()
			}
			if !errors.Is(readErr, fs.ErrNotExist) && firstErr == nil {
				firstErr = readErr
			}
			continue
		}
		if row.named.Name != "" {
			return row.named, row.fallback, nil
		}
		if found {
			return threadTitle{}, row.fallback, nil
		}
	}
	return threadTitle{}, threadTitle{}, firstErr
}

func readSingleStateDBRowCached(ctx context.Context, dbPath, threadID string) (codexStateDBRow, bool, error) {
	key, exists, err := statCodexFile(dbPath, true)
	if err != nil || !exists {
		return codexStateDBRow{}, false, err
	}
	codexStateCacheMu.Lock()
	snap, ok := codexStateCache[dbPath]
	codexStateCacheMu.Unlock()
	if !ok || snap.key != key {
		rows, truncated, loadErr := loadStateDBTitleSnapshot(ctx, dbPath)
		if errors.Is(loadErr, fs.ErrNotExist) {
			return codexStateDBRow{}, false, nil
		}
		if loadErr != nil {
			return codexStateDBRow{}, false, loadErr
		}
		if freshKey, exists, statErr := statCodexFile(dbPath, true); statErr == nil && exists {
			key = freshKey
		}
		snap = codexStateDBSnapshot{key: key, rows: rows, truncated: truncated}
		codexStateCacheMu.Lock()
		if len(codexStateCache) >= codexMaxCachedPaths {
			clear(codexStateCache)
		}
		codexStateCache[dbPath] = snap
		codexStateCacheMu.Unlock()
	}
	if row, found := snap.rows[threadID]; found {
		return row, true, nil
	}
	if snap.truncated {
		named, fallback, found, err := readSingleStateDBTitle(ctx, dbPath, threadID)
		return codexStateDBRow{named: named, fallback: fallback}, found, err
	}
	return codexStateDBRow{}, false, nil
}

func loadStateDBTitleSnapshot(ctx context.Context, dbPath string) (map[string]codexStateDBRow, bool, error) {
	var (
		out       map[string]codexStateDBRow
		truncated bool
	)
	err := sqliteread.ReadRetry(ctx, dbPath, codexStateDBRetry, codexStateDBWait, func(tx *sql.Tx) error {
		var qerr error
		out, truncated, qerr = queryAllCodexStateDBTitles(ctx, tx)
		return qerr
	})
	if err != nil {
		return nil, false, err
	}
	return out, truncated, nil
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
	query := fmt.Sprintf("SELECT id, %s, %s, %s, %s FROM threads LIMIT ?",
		nameExpr, titleExpr, updatedSExpr, updatedMSExpr)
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
