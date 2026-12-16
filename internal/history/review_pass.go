//go:build historyupload_qa

package history

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
)

func (p *inventory) reopenFailures(ctx context.Context, tx *sql.Tx, eid string) error {
	for {
		var id slotID
		err := tx.QueryRowContext(ctx, `SELECT s.run,s.rank FROM upload_v2_slots s JOIN upload_v2_members m USING(run,rank) JOIN upload_v2_runs r USING(run)
   JOIN upload_v2_stage a ON a.member=m.member AND a.enrollment=m.enrollment
   WHERE m.enrollment=? AND r.authority=? AND r.closed=0 AND s.result IN (?,?) AND m.result=? AND a.skip='' LIMIT 1`, eid, p.routes[eid].authority, failed, uncertain, failed).Scan(&id.run, &id.rank)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := changeOne(ctx, tx, "UPDATE upload_v2_runs SET remaining=remaining+1 WHERE run=? AND closed=0", id.run); err != nil {
			return err
		}
		if err := changeOne(ctx, tx, "UPDATE upload_v2_slots SET result=0 WHERE run=? AND rank=?", id.run, id.rank); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE upload_v2_members AS m SET result=0 WHERE run=? AND rank=? AND result=? AND EXISTS(SELECT 1 FROM upload_v2_stage a WHERE a.member=m.member AND a.enrollment=m.enrollment AND a.skip='')`, id.run, id.rank, failed); err != nil {
			return err
		}
	}
}

func (p *inventory) completePass(ctx context.Context, w *routeWork, stopped bool) error {
	eid := w.b.project.EnrollmentID
	if p.routes[eid].resumeOnly {
		return nil
	}
	fresh, t, _, _, ok, err := recheckRouteProject(p.opts, eid, p.opts.Now())
	if err != nil || !ok || p.opts.authority(fresh, t) != p.routes[eid].authority {
		return err
	}
	if p.opts.ReviewAllowed != nil && !p.opts.ReviewAllowed() {
		return nil
	}
	err = p.opts.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		after := ""
		for {
			var run, intent string
			err := tx.QueryRowContext(ctx, `SELECT run,intent FROM upload_v2_runs WHERE enrollment=? AND authority=? AND closed=0 AND run>? ORDER BY run LIMIT 1`, eid, p.routes[eid].authority, after).Scan(&run, &intent)
			if errors.Is(err, sql.ErrNoRows) {
				return ctx.Err()
			}
			if err != nil {
				return err
			}
			if err := p.observe(ctx, tx, eid, run, intent == p.intent, stopped); err != nil {
				return err
			}
			after = run
		}
	})
	if err == nil {
		p.opts.pump.signal()
	}
	return err
}

const observedMembers = `SELECT m.member,coalesce(a.skip,o.reason,?) FROM upload_v2_members m JOIN upload_v2_slots s USING(run,rank)
 LEFT JOIN upload_v2_stage a ON a.enrollment=m.enrollment AND a.member=m.member
 LEFT JOIN upload_v2_observed o ON o.source=s.source AND o.member=m.member
 WHERE m.run=? AND m.result=0 AND (? OR a.member IS NOT NULL)
 AND (? OR coalesce(a.skip,o.reason,?)<>'')`

func (p *inventory) observe(ctx context.Context, tx *sql.Tx, eid, run string, same, stopped bool) error {
	var unobserved bool
	if same {
		rows, err := tx.QueryContext(ctx, "SELECT DISTINCT source FROM upload_v2_slots WHERE run=? AND result=0", run)
		if err != nil {
			return err
		}
		for rows.Next() {
			var source string
			if err := rows.Scan(&source); err != nil {
				_ = rows.Close()
				return err
			}
			if p.sources[source] == nil || !sourceConsented(p.sources[source], p.opts, p.works[eid].b.project.Policy.Global()) {
				unobserved = true
			}
		}
		if err := closeRows(rows); err != nil {
			return err
		}
	}
	if unobserved {
		return nil
	}
	args := []any{SkipUnreadable, run, same, stopped, SkipUnreadable}
	settle := !p.opts.Supervised
	if !settle && same && !stopped {
		rows, err := tx.QueryContext(ctx, observedMembers+" ORDER BY m.rank,m.ordinal", args...)
		if err != nil {
			return err
		}
		h := sha256.New()
		count := 0
		for rows.Next() {
			var key, reason string
			if err := rows.Scan(&key, &reason); err != nil {
				_ = rows.Close()
				return err
			}
			if reason == SkipUnreadable {
				h.Write([]byte(reviewHash(key)))
				count++
			}
		}
		if err := closeRows(rows); err != nil {
			return err
		}
		fp := hex.EncodeToString(h.Sum(nil))
		var passes int
		if err := tx.QueryRowContext(ctx, `UPDATE upload_v2_runs SET deferred=?,passes=CASE WHEN ? THEN 0 WHEN deferred=? THEN passes+1 ELSE 1 END WHERE run=? RETURNING passes`, fp, count == 0, fp, run).Scan(&passes); err != nil {
			return err
		}
		settle = passes >= 3
	}
	for {
		var key, reason string
		err := tx.QueryRowContext(ctx, observedMembers+` AND (NOT ? OR coalesce(a.skip,o.reason,?)<>?) AND (? OR coalesce(a.skip,o.reason,?)<>?) LIMIT 1`, append(args, p.opts.Supervised, SkipUnreadable, SkipActive, settle, SkipUnreadable, SkipUnreadable)...).Scan(&key, &reason)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if reason == SkipAlreadyHeld {
			reason = "held_after_freeze"
		}
		if _, err := tx.ExecContext(ctx, "UPDATE upload_v2_slots SET reason=? WHERE (run,rank)=(SELECT run,rank FROM upload_v2_members WHERE enrollment=? AND member=?)", reason, eid, key); err != nil {
			return err
		}
		if err := loseMember(ctx, tx, eid, key); err != nil {
			return err
		}
		if err := finishMember(ctx, tx, eid, key, skipped, p.opts.Now()); err != nil {
			return err
		}
	}
}
