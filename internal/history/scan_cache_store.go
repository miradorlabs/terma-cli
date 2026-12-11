package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const scanCacheCols = `source_system, session_id, file_path, mod_time_ns, size_bytes, file_count, extra_digest, token_hash, parser_version, segments_json`

func scanCacheRowFrom(scan func(dest ...any) error) (scanCacheRow, bool, error) {
	var (
		row     scanCacheRow
		version int
		segs    string
	)
	if err := scan(&row.sourceSystem, &row.sessionID, &row.fp.filePath, &row.fp.modTimeNS, &row.fp.sizeBytes, &row.fp.fileCount, &row.fp.extraDigest, &row.fp.tokenHash, &version, &segs); err != nil {
		return scanCacheRow{}, false, err
	}
	if version != scanCacheParserVersion {
		return scanCacheRow{}, false, nil
	}
	if err := json.Unmarshal([]byte(segs), &row.segments); err != nil {
		return scanCacheRow{}, false, nil
	}
	return row, true, nil
}

func loadScanCacheRow(ctx context.Context, q queryer, sourceSystem, sessionID string) (scanCacheRow, bool, error) {
	r := q.QueryRowContext(ctx, `SELECT `+scanCacheCols+` FROM scan_cache WHERE source_system = ? AND session_id = ?`, sourceSystem, sessionID)
	row, ok, err := scanCacheRowFrom(r.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return scanCacheRow{}, false, nil
	}
	return row, ok, err
}

func loadScanCacheSnapshot(ctx context.Context, path, account, profile string) (map[string]scanCacheRow, error) {
	out := map[string]scanCacheRow{}
	err := readLedger(ctx, path, func(tx *sql.Tx) error {
		if err := checkMeta(ctx, tx, account, profile); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+scanCacheCols+` FROM scan_cache`)
		if err != nil {
			return err
		}
		clear(out)
		for rows.Next() {
			row, ok, err := scanCacheRowFrom(rows.Scan)
			if err != nil {
				_ = rows.Close()
				return err
			}
			if ok {
				out[scanCacheKey(row.sourceSystem, row.sessionID)] = row
			}
		}
		return closeRows(rows)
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
				row.fp.extraDigest, row.fp.tokenHash, scanCacheParserVersion, string(b), now.UnixNano()); err != nil {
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
