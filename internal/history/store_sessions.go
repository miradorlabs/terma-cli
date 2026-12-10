package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

const (
	sessionStateInProgress = "in_progress"
	sessionStateDone       = "done"
	sessionStateFailed     = "failed"
)

const sessionCols = `enrollment, session_key, project_id, source_system, session_id, state, updated_at_ns, source_mod_time_ns, records, bytes, stream_offsets_json, attempts, last_strike_at_ns, failed_reason, rejected_records, acked_chunks, acked_chain_hash, chunk_target_bytes, stamp_version`

func toNS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNS(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

func offsetsJSON(offsets map[string]int64) string {
	if len(offsets) == 0 {
		return ""
	}
	b, err := json.Marshal(offsets)
	if err != nil {
		return ""
	}
	return string(b)
}

func parseOffsets(raw string) map[string]int64 {
	if raw == "" {
		return nil
	}
	var out map[string]int64
	if json.Unmarshal([]byte(raw), &out) != nil || len(out) == 0 {
		return nil
	}
	return out
}

func putSessionRecord(ctx context.Context, q queryer, verb, enrollment, projectID, state string, rec SessionRecord) error {
	_, err := q.ExecContext(ctx, verb+` INTO sessions (`+sessionCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, ?, ?, ?, ?)`,
		enrollment, SessionKey(rec.SourceSystem, rec.SessionID), projectID, rec.SourceSystem, rec.SessionID, state,
		toNS(rec.UpdatedAt), toNS(rec.SourceModTime), rec.Records, rec.Bytes, offsetsJSON(rec.StreamOffsets),
		rec.Attempts, toNS(rec.LastStrikeAt), rec.AckedChunks, rec.AckedChainHash, rec.ChunkTargetBytes, rec.StampVersion)
	return err
}

func putFailedRecord(ctx context.Context, q queryer, verb, enrollment, projectID string, frec FailedRecord) error {
	_, err := q.ExecContext(ctx, verb+` INTO sessions (`+sessionCols+`) VALUES (?, ?, ?, ?, ?, 'failed', ?, ?, 0, 0, '', 0, 0, ?, ?, 0, '', 0, '')`,
		enrollment, SessionKey(frec.SourceSystem, frec.SessionID), projectID, frec.SourceSystem, frec.SessionID,
		toNS(frec.FailedAt), toNS(frec.SourceModTime), frec.Reason, frec.RejectedRecords)
	return err
}

func importRouteState(ctx context.Context, q queryer, verb string, st RouteState) error {
	for _, rec := range st.Done {
		if err := putSessionRecord(ctx, q, verb, st.Enrollment, st.ProjectID, sessionStateDone, rec); err != nil {
			return err
		}
	}
	for _, rec := range st.InProgress {
		if err := putSessionRecord(ctx, q, verb, st.Enrollment, st.ProjectID, sessionStateInProgress, rec); err != nil {
			return err
		}
	}
	for _, frec := range st.Failed {
		if err := putFailedRecord(ctx, q, verb, st.Enrollment, st.ProjectID, frec); err != nil {
			return err
		}
	}
	return nil
}

func loadRouteState(ctx context.Context, q queryer, account, profile, enrollment, projectID string) (RouteState, bool, error) {
	st := NewRouteState(account, profile, enrollment, projectID)
	rows, err := q.QueryContext(ctx, `SELECT project_id, source_system, session_id, state, updated_at_ns, source_mod_time_ns, records, bytes, stream_offsets_json, attempts, last_strike_at_ns, failed_reason, rejected_records, acked_chunks, acked_chain_hash, chunk_target_bytes, stamp_version FROM sessions WHERE enrollment = ?`, enrollment)
	if err != nil {
		return RouteState{}, false, err
	}
	found := false
	for rows.Next() {
		var (
			pid, srcSys, sid, state, offsets, reason, hash, stamp string
			updated, mod, bytes, strike, rejected                 int64
			records, attempts, acked, target                      int
		)
		if err := rows.Scan(&pid, &srcSys, &sid, &state, &updated, &mod, &records, &bytes, &offsets, &attempts, &strike, &reason, &rejected, &acked, &hash, &target, &stamp); err != nil {
			_ = rows.Close()
			return RouteState{}, false, err
		}
		found = true
		if pid != "" && st.ProjectID == "" {
			st.ProjectID = pid
		}
		k := SessionKey(srcSys, sid)
		switch state {
		case sessionStateFailed:
			st.Failed[k] = FailedRecord{SourceSystem: srcSys, SessionID: sid, FailedAt: fromNS(updated), Reason: reason, RejectedRecords: rejected, SourceModTime: fromNS(mod)}
		default:
			rec := SessionRecord{
				SourceSystem:     srcSys,
				SessionID:        sid,
				UpdatedAt:        fromNS(updated),
				SourceModTime:    fromNS(mod),
				Records:          records,
				Bytes:            bytes,
				StreamOffsets:    parseOffsets(offsets),
				Attempts:         attempts,
				LastStrikeAt:     fromNS(strike),
				AckedChunks:      acked,
				AckedChainHash:   hash,
				ChunkTargetBytes: target,
				StampVersion:     stamp,
			}
			if state == sessionStateDone {
				st.Done[k] = rec
			} else {
				st.InProgress[k] = rec
			}
		}
	}
	if err := closeRows(rows); err != nil {
		return RouteState{}, false, err
	}
	return st, found, nil
}

func (s *Store) LoadRouteState(enrollment, projectID string) (RouteState, bool, error) {
	var (
		st    RouteState
		found bool
	)
	err := s.read(func(ctx context.Context, q queryer) error {
		var err error
		st, found, err = loadRouteState(ctx, q, s.account, s.profile, enrollment, projectID)
		return err
	})
	return st, found, err
}

func (s *Store) ReplaceRouteState(st RouteState) error {
	return s.write(false, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE enrollment = ?`, st.Enrollment); err != nil {
			return err
		}
		return importRouteState(ctx, tx, "INSERT OR REPLACE", st)
	})
}

func (s *Store) PutInProgress(enrollment, projectID string, rec SessionRecord, durable bool) error {
	return s.write(durable, func(ctx context.Context, tx *sql.Tx) error {
		return putSessionRecord(ctx, tx, "INSERT OR REPLACE", enrollment, projectID, sessionStateInProgress, rec)
	})
}

func (s *Store) PutDone(enrollment, projectID string, rec SessionRecord) error {
	return s.write(true, func(ctx context.Context, tx *sql.Tx) error {
		return putSessionRecord(ctx, tx, "INSERT OR REPLACE", enrollment, projectID, sessionStateDone, rec)
	})
}

func (s *Store) PutFailed(enrollment, projectID string, frec FailedRecord) error {
	return s.write(false, func(ctx context.Context, tx *sql.Tx) error {
		return putFailedRecord(ctx, tx, "INSERT OR REPLACE", enrollment, projectID, frec)
	})
}

func (s *Store) UpdateCheckpoint(enrollment, key string, acked int, chainHash string) error {
	return s.write(false, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE sessions SET acked_chunks = ?, acked_chain_hash = ? WHERE enrollment = ? AND session_key = ? AND state = 'in_progress'`, acked, chainHash, enrollment, key)
		return err
	})
}

func (s *Store) DeleteSession(enrollment, key string) error {
	return s.write(false, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE enrollment = ? AND session_key = ?`, enrollment, key)
		return err
	})
}

func doneOffsets(ctx context.Context, q queryer, account, profile, enrollment, key string) (map[string]int64, bool, error) {
	if err := checkMeta(ctx, q, account, profile); err != nil {
		return nil, false, err
	}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT stream_offsets_json FROM sessions WHERE enrollment = ? AND session_key = ? AND state = 'done'`, enrollment, key).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	offsets := parseOffsets(strings.TrimSpace(raw))
	return offsets, len(offsets) > 0, nil
}
