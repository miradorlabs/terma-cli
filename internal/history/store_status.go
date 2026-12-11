package history

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

const backfillStatusCols = `generation, state, started_at_ns, updated_at_ns, sessions_done, sessions_remaining, sessions_failed, bytes_sent, wire_bytes_sent, current_rate_bps, last_error, worker_pid, deferred_fingerprint, deferred_passes`

func (s *Store) WriteBackfillStatus(ctx context.Context, st backfillmeta.Status) error {
	if st.UpdatedAt.IsZero() {
		st.UpdatedAt = time.Now()
	}
	return s.write(false, func(_ context.Context, tx *sql.Tx) error {
		wctx := context.WithoutCancel(ctx)
		_, err := tx.ExecContext(wctx, `INSERT INTO backfill_status (id, `+backfillStatusCols+`) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  generation = excluded.generation, state = excluded.state, started_at_ns = excluded.started_at_ns,
  updated_at_ns = excluded.updated_at_ns, sessions_done = excluded.sessions_done,
  sessions_remaining = excluded.sessions_remaining, sessions_failed = excluded.sessions_failed,
  bytes_sent = excluded.bytes_sent, wire_bytes_sent = excluded.wire_bytes_sent,
  current_rate_bps = excluded.current_rate_bps, last_error = excluded.last_error,
  worker_pid = excluded.worker_pid, deferred_fingerprint = excluded.deferred_fingerprint,
  deferred_passes = excluded.deferred_passes
WHERE excluded.generation >= backfill_status.generation`,
			int64(st.Generation), st.State, toNS(st.StartedAt), toNS(st.UpdatedAt), st.SessionsDone, st.SessionsRemaining,
			st.SessionsFailed, st.BytesSent, st.WireBytesSent, st.CurrentRateBps, st.LastError, st.WorkerPID,
			st.DeferredFingerprint, st.DeferredPasses)
		return err
	})
}

func (s *Store) ReadBackfillStatus(ctx context.Context) (backfillmeta.Status, bool, error) {
	var (
		st backfillmeta.Status
		ok bool
	)
	err := s.read(func(_ context.Context, q queryer) error {
		var err error
		st, ok, err = readBackfillStatus(context.WithoutCancel(ctx), q)
		return err
	})
	return st, ok, err
}

func readBackfillStatus(ctx context.Context, q queryer) (backfillmeta.Status, bool, error) {
	var (
		st                      backfillmeta.Status
		gen, started, updated   int64
		done, remaining, failed int
		bytes, wire, rate       int64
		lastErr, fingerprint    string
		pid, passes             int
		state                   string
	)
	err := q.QueryRowContext(ctx, `SELECT `+backfillStatusCols+` FROM backfill_status WHERE id = 1`).Scan(
		&gen, &state, &started, &updated, &done, &remaining, &failed, &bytes, &wire, &rate, &lastErr, &pid, &fingerprint, &passes)
	if errors.Is(err, sql.ErrNoRows) {
		return st, false, nil
	}
	if err != nil {
		return st, false, err
	}
	st = backfillmeta.Status{
		Generation:          uint64(gen),
		State:               state,
		StartedAt:           fromNS(started),
		UpdatedAt:           fromNS(updated),
		SessionsDone:        done,
		SessionsRemaining:   remaining,
		SessionsFailed:      failed,
		BytesSent:           bytes,
		WireBytesSent:       wire,
		CurrentRateBps:      rate,
		LastError:           lastErr,
		WorkerPID:           pid,
		DeferredFingerprint: fingerprint,
		DeferredPasses:      passes,
	}
	return st, true, nil
}

func ReadBackfillStatus(ctx context.Context, stateDir, account, profile string) (backfillmeta.Status, bool, error) {
	path, err := DBPath(stateDir, account, profile)
	if err != nil {
		return backfillmeta.Status{}, false, err
	}
	if !dbExists(path) {
		return backfillmeta.Status{}, false, nil
	}
	var (
		st backfillmeta.Status
		ok bool
	)
	err = readLedger(ctx, path, func(tx *sql.Tx) error {
		var err error
		st, ok, err = readBackfillStatus(ctx, tx)
		return err
	})
	if isNotExist(err) {
		return backfillmeta.Status{}, false, nil
	}
	return st, ok, err
}
