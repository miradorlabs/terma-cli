package history

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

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
