package backfillmeta

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/sqliteread"
)

const (
	StateIdle               = "idle"
	StateQueued             = "queued"
	StateRunning            = "running"
	StateYielded            = "yielded"
	StatePaused             = "paused"
	StatePausedAuth         = "paused_auth"
	StateDeferredRetry      = "deferred_retry"
	StateRetryBackoff       = "retry_backoff"
	StateOffline            = "offline"
	StateThrottled          = "throttled"
	StateComplete           = "complete"
	StateCompleteWithIssues = "complete_with_issues"
)

const refusedSince = "refused since "

func RefusedFingerprint(since time.Time) string {
	return refusedSince + since.UTC().Format(time.RFC3339)
}

func (st Status) RefusedSince() (time.Time, bool) {
	at, ok := strings.CutPrefix(st.DeferredFingerprint, refusedSince)
	since, err := time.Parse(time.RFC3339, at)
	return since, ok && err == nil
}

type Status struct {
	Generation          uint64
	State               string
	StartedAt           time.Time
	UpdatedAt           time.Time
	SessionsDone        int
	SessionsRemaining   int
	SessionsFailed      int
	BytesSent           int64
	WireBytesSent       int64
	CurrentRateBps      int64
	LastError           string
	WorkerPID           int
	DeferredFingerprint string
	DeferredPasses      int
}

const StatusColumns = `generation, state, started_at_ns, updated_at_ns, sessions_done, sessions_remaining, sessions_failed, bytes_sent, wire_bytes_sent, current_rate_bps, last_error, worker_pid, deferred_fingerprint, deferred_passes`
const StatusQuery = `SELECT ` + StatusColumns + ` FROM backfill_status WHERE id = 1`

func (st *Status) Scan(row *sql.Row) (generation, started, updated int64, err error) {
	err = row.Scan(&generation, &st.State, &started, &updated, &st.SessionsDone, &st.SessionsRemaining,
		&st.SessionsFailed, &st.BytesSent, &st.WireBytesSent, &st.CurrentRateBps, &st.LastError, &st.WorkerPID, &st.DeferredFingerprint, &st.DeferredPasses)
	return
}

const statusReadAttempts = 3

func ReadStatus(ctx context.Context, dbPath string) (Status, bool, error) {
	var (
		st    Status
		found bool
		err   error
	)
	for range statusReadAttempts {
		st, found, err = readStatusOnce(ctx, dbPath)
		if !errors.Is(err, sqliteread.ErrChanged) {
			break
		}
	}
	return st, found, err
}

func readStatusOnce(ctx context.Context, dbPath string) (Status, bool, error) {
	var st Status
	found := false
	err := sqliteread.Read(ctx, dbPath, func(tx *sql.Tx) error {
		gen, started, updated, err := st.Scan(tx.QueryRowContext(ctx, StatusQuery))
		if errors.Is(err, sql.ErrNoRows) || err != nil && strings.Contains(err.Error(), "no such table") {
			return nil
		}
		if err != nil {
			return err
		}
		st.Generation = uint64(max(gen, 0))
		st.StartedAt, st.UpdatedAt = fromNS(started), fromNS(updated)
		found = true
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return Status{}, false, nil
	}
	return st, found, err
}

func fromNS(ns int64) time.Time {
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}
