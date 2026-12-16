package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const scanCacheCols = `source_system, session_id, file_path, mod_time_ns, size_bytes, file_count, extra_digest, token_hash, parser_version, segments_json`

func scanCacheRowFrom(scan func(dest ...any) error, verify bool) (scanCacheRow, bool, error) {
	var (
		row     scanCacheRow
		version int
		segs    string
	)
	if err := scan(&row.sourceSystem, &row.sessionID, &row.fp.filePath, &row.fp.modTimeNS, &row.fp.sizeBytes, &row.fp.fileCount, &row.fp.extraDigest, &row.fp.tokenHash, &version, &segs, &row.seenNS); err != nil {
		return scanCacheRow{}, false, err
	}
	if verify && version != 6 || !verify && version != scanCacheParserVersion {
		return scanCacheRow{}, false, nil
	}
	if err := json.Unmarshal([]byte(segs), &row.segments); err != nil {
		return scanCacheRow{}, false, nil
	}
	return row, true, nil
}

func loadScanCacheRow(ctx context.Context, q queryer, sourceSystem, sessionID string, verify bool) (scanCacheRow, bool, error) {
	r := q.QueryRowContext(ctx, `SELECT `+scanCacheCols+`, seen_at_ns FROM scan_cache WHERE source_system = ? AND session_id = ?`, sourceSystem, sessionID)
	row, ok, err := scanCacheRowFrom(r.Scan, verify)
	if errors.Is(err, sql.ErrNoRows) {
		return scanCacheRow{}, false, nil
	}
	return row, ok, err
}

func loadScanCacheBatch(ctx context.Context, q queryer, files []agents.HistoryFile, resumable map[string]bool, out map[string]scanCacheRow) error {
	if len(files) == 0 {
		return nil
	}
	parents := newParentRoutes(files)
	args := make([]any, 1, len(files)+1)
	args[0] = files[0].SourceSystem
	for _, f := range files {
		_, parent := parents[f.SessionID]
		if f.SourceSystem != files[0].SourceSystem || f.Active || f.CompanionReadError != "" || f.OutsideSince && !parent && !resumable[SessionKey(f.SourceSystem, f.SessionID)] {
			continue
		}
		args = append(args, f.SessionID)
	}
	if len(args) == 1 {
		return nil
	}
	query := `SELECT ` + scanCacheCols + `, seen_at_ns FROM scan_cache WHERE source_system = ? AND session_id IN (?` + strings.Repeat(",?", len(args)-2) + ")"
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		row, ok, err := scanCacheRowFrom(rows.Scan, false)
		if err != nil {
			return err
		}
		if ok {
			out[scanCacheKey(row.sourceSystem, row.sessionID)] = row
		}
	}
	return rows.Err()
}

func loadScanCacheSnapshot(ctx context.Context, path, account, profile string, sources []discoveredSource, resumable map[string]bool) (map[string]scanCacheRow, error) {
	out := map[string]scanCacheRow{}
	err := readLedger(ctx, path, func(tx *sql.Tx) error {
		if err := checkMeta(ctx, tx, account, profile); err != nil {
			return err
		}
		clear(out)
		for _, ds := range sources {
			for batch := range slices.Chunk(ds.files, defaultWaveFamilies) {
				if err := loadScanCacheBatch(ctx, tx, batch, resumable, out); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return out, err
}

func (s *Store) putScanCacheRows(rows []scanCacheRow, now time.Time) error {
	return s.write(false, func(ctx context.Context, tx *sql.Tx) error {
		for _, row := range rows {
			segs := row.segments
			if segs == nil {
				segs = []cachedSegment{}
			}
			b, err := json.Marshal(segs)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO scan_cache (`+scanCacheCols+`, seen_at_ns) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				row.sourceSystem, row.sessionID, row.fp.filePath, row.fp.modTimeNS, row.fp.sizeBytes, row.fp.fileCount,
				row.fp.extraDigest, row.fp.tokenHash, row.version, string(b), now.UnixNano()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) pruneScanCache(before time.Time) error {
	return s.write(false, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM scan_cache WHERE seen_at_ns < ?`, before.UnixNano())
		return err
	})
}
