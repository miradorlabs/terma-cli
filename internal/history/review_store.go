package history

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

const reviewSchema = `
CREATE TABLE IF NOT EXISTS upload_v2_frontier(run TEXT NOT NULL,member TEXT NOT NULL,root TEXT NOT NULL,digest TEXT NOT NULL,assigned INTEGER NOT NULL DEFAULT 0,excluded INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(run,member));
CREATE TABLE IF NOT EXISTS upload_v2_runs (
 run TEXT PRIMARY KEY, request TEXT NOT NULL, intent TEXT NOT NULL,
 enrollment TEXT NOT NULL, project TEXT NOT NULL, authority TEXT NOT NULL,
 source TEXT NOT NULL,generation TEXT NOT NULL, staged INTEGER NOT NULL DEFAULT 0, exhausted INTEGER NOT NULL DEFAULT 0, fixed INTEGER NOT NULL DEFAULT 0, cutoff TEXT NOT NULL, sequence INTEGER NOT NULL,
 total INTEGER NOT NULL, excluded INTEGER NOT NULL, remaining INTEGER NOT NULL,
 deferred TEXT NOT NULL DEFAULT '', passes INTEGER NOT NULL DEFAULT 0,
 closed INTEGER NOT NULL DEFAULT 0, acknowledged INTEGER NOT NULL DEFAULT 0,
 notice BLOB, due INTEGER NOT NULL DEFAULT 0, failures INTEGER NOT NULL DEFAULT 0,
 UNIQUE(request,enrollment,source)
);
CREATE INDEX IF NOT EXISTS upload_v2_open ON upload_v2_runs(intent,closed,enrollment);
CREATE INDEX IF NOT EXISTS upload_v2_due ON upload_v2_runs(due,run) WHERE notice IS NOT NULL;
CREATE TABLE IF NOT EXISTS upload_v2_owners (
 request TEXT NOT NULL, run TEXT NOT NULL, PRIMARY KEY(request,run)
);
CREATE TABLE IF NOT EXISTS upload_v2_slots (
 run TEXT NOT NULL, rank INTEGER NOT NULL, source TEXT NOT NULL, root TEXT NOT NULL,
 attempt INTEGER NOT NULL DEFAULT 1, chunk INTEGER NOT NULL DEFAULT 0,
 witness INTEGER NOT NULL DEFAULT 0, lost INTEGER NOT NULL DEFAULT 0,
 confirmed INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '', possible INTEGER NOT NULL DEFAULT 0, result INTEGER NOT NULL DEFAULT 0,
 prefix BLOB NOT NULL DEFAULT (zeroblob(32)), pending_chain BLOB, pending_key TEXT NOT NULL DEFAULT '', pending_path TEXT NOT NULL DEFAULT '',
 pending_hash TEXT NOT NULL DEFAULT '', terminal INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(run,rank), UNIQUE(run,source,root)
);
CREATE TABLE IF NOT EXISTS upload_v2_members (
 run TEXT NOT NULL, rank INTEGER NOT NULL, ordinal INTEGER NOT NULL,
 enrollment TEXT NOT NULL, member TEXT NOT NULL, fingerprint TEXT NOT NULL,
 parent TEXT NOT NULL, stamp TEXT NOT NULL, target INTEGER NOT NULL,
 acked INTEGER NOT NULL DEFAULT 0,chain TEXT NOT NULL DEFAULT '',
 result INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(run,rank,ordinal),
 UNIQUE(enrollment,member)
);
`

func (s *Store) initReview() error {
	return s.write(true, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, reviewSchema)
		return err
	})
}

type slotID struct {
	run  string
	rank uint32
}

func changeOne(ctx context.Context, tx *sql.Tx, stmt string, args ...any) error {
	res, err := tx.ExecContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errInventory
	}
	return nil
}

func closeReady(ctx context.Context, tx *sql.Tx, run string, now time.Time) error {
	var total, excluded uint64
	var source string
	err := tx.QueryRowContext(ctx, `SELECT total,excluded,source FROM upload_v2_runs WHERE run=? AND remaining=0 AND closed=0 AND exhausted=1`, run).Scan(&total, &excluded, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	id, err := uuid.Parse(run)
	if err != nil {
		return errInventory
	}
	c, err := newClose(id, source, total, excluded)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT rank,result FROM upload_v2_slots WHERE run=? ORDER BY rank`, run)
	if err != nil {
		return err
	}
	for rows.Next() {
		var rank uint32
		var d disposition
		if err := rows.Scan(&rank, &d); err != nil {
			_ = rows.Close()
			return err
		}
		if err := c.add(rank, d); err != nil {
			_ = rows.Close()
			return err
		}
	}
	if err := closeRows(rows); err != nil {
		return err
	}
	body, err := c.finish()
	if err != nil {
		return err
	}
	if err := changeOne(ctx, tx, `UPDATE upload_v2_runs SET closed=1, notice=?, due=? WHERE run=? AND closed=0`, body, toNS(now), run); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM upload_v2_members WHERE run=?", run)
	return err
}

func (id slotID) settle(ctx context.Context, tx *sql.Tx, d disposition, now time.Time) error {
	if d < sent || d > uncertain {
		return errInventory
	}
	if err := changeOne(ctx, tx, `UPDATE upload_v2_slots SET result=? WHERE run=? AND rank=? AND result=0`, d, id.run, id.rank); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE upload_v2_members SET result=? WHERE run=? AND rank=? AND result=0", d, id.run, id.rank); err != nil {
		return err
	}
	if err := changeOne(ctx, tx, `UPDATE upload_v2_runs SET remaining=remaining-1,passes=CASE WHEN ? THEN 0 ELSE passes END WHERE run=? AND remaining>0 AND closed=0`, d == sent, id.run); err != nil {
		return err
	}
	return closeReady(ctx, tx, id.run, now)
}

func finishMember(ctx context.Context, tx *sql.Tx, enrollment, key string, d disposition, now time.Time) error {
	var id slotID
	err := tx.QueryRowContext(ctx, `UPDATE upload_v2_members SET result=? WHERE enrollment=? AND member=? AND result=0 RETURNING run,rank`, d, enrollment, key).Scan(&id.run, &id.rank)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if d == untracked {
		if _, err := tx.ExecContext(ctx, "UPDATE upload_v2_runs SET passes=0 WHERE run=? AND passes>0", id.run); err != nil {
			return err
		}
	}
	var n int
	var worst disposition
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE result=0), min(result) FROM upload_v2_members WHERE run=? AND rank=?`, id.run, id.rank).Scan(&n, &worst); err != nil {
		return err
	}
	if n != 0 {
		return nil
	}
	var possible, confirmed, witness bool
	if err := tx.QueryRowContext(ctx, `SELECT possible OR terminal,confirmed,witness FROM upload_v2_slots WHERE run=? AND rank=?`, id.run, id.rank).Scan(&possible, &confirmed, &witness); err != nil {
		return err
	}
	switch {
	case confirmed && worst == untracked:
		worst = sent
		if !witness {
			worst = skipped
			if err := changeOne(ctx, tx, "UPDATE upload_v2_slots SET reason='no_session' WHERE run=? AND rank=?", id.run, id.rank); err != nil {
				return err
			}
		}
	case possible || confirmed:
		worst = uncertain
	case worst == skipped:
		var anyFailed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM upload_v2_members WHERE run=? AND rank=? AND result=?)`, id.run, id.rank, failed).Scan(&anyFailed); err != nil {
			return err
		}
		if anyFailed {
			worst = failed
		}
	}
	return id.settle(ctx, tx, worst, now)
}
