//go:build historyupload_qa

package history

import (
	"context"
	"database/sql"
	"slices"
)

func (pool *reviewPool) planRoute(w *routeWork) error {
	if err := pool.holdings(w); err != nil || w.b.carry != nil {
		return err
	}
	p := pool.p
	ri := p.routes[w.b.project.EnrollmentID]
	if err := pool.flushReady(pool.work, w, !ri.resumeOnly); err != nil || w.b.carry != nil {
		return err
	}
	if p.opts.PlanFirst {
		return nil
	}
	return pool.feed(true)
}

func (pool *reviewPool) lookup(w *routeWork, plans []*routeSessionPlan) (held HeldSet, err error) {
	b := w.b
	for _, sp := range plans {
		b.sessions[sp.key] = sp
	}
	defer clear(b.sessions)
	l := pool.q.l
	l.mu.Lock()
	ids := holdingsIDs(b, plans, nil, pool.p.report)
	l.mu.Unlock()
	opts := pool.p.opts
	if opts.Holdings == nil {
		return HeldSet{}, nil
	}
	if opts.PlanFirst || pool.dispatched == pool.p.routes[b.project.EnrollmentID].total {
		return checkCandidateHoldings(pool.work, opts, b, ids)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		held, err = checkCandidateHoldings(pool.work, opts, b, ids)
	}()
	sendErr := pool.feed(false)
	if sendErr != nil {
		pool.cancel(sendErr)
	}
	<-done
	if sendErr != nil {
		return HeldSet{}, sendErr
	}
	return held, err
}

func (pool *reviewPool) holdings(w *routeWork) error {
	ctx, p := pool.work, pool.p
	b := w.b
	eid := b.project.EnrollmentID
	hasResume := len(w.st.InProgress) > 0 || p.opts.RetryFailed && len(w.st.Failed) > 0
	for {
		plans, err := p.page(ctx, eid, `checked=0 AND skip='' ORDER BY resume DESC,activity DESC,source,root LIMIT 256`)
		if err != nil || len(plans) == 0 {
			return err
		}
		fresh, cur, skip, reason, ok, fatal := recheckRouteProject(p.opts, eid, p.opts.Now())
		if fatal != nil {
			return fatal
		}
		if !ok || p.opts.authority(fresh, cur) != p.routes[eid].authority {
			pool.wait()
			stopRouteWithIssue(b, len(plans), skip, reason, BlockPhasePlan, p.report, p.sum)
			return nil
		}
		epochs := orgEpochSnapshot(fresh.Projects, b.project.OrganizationID, b.project.AuthURL)
		result, lookupErr := pool.lookup(w, plans)
		if lookupErr != nil || p.opts.Holdings == nil {
			pool.wait()
		}
		if ctx.Err() != nil {
			if lookupErr != nil {
				return lookupErr
			}
			return ctx.Err()
		}
		var blocked ProgressEvent
		report := func(ev ProgressEvent) { blocked = ev }
		l := pool.q.l
		l.mu.Lock()
		upload, held, heldSet, _, stopped, err := applyHoldings(ctx, p.opts, epochs, b, &w.st, plans, nil, false, report, p.blocked, p.sum, result, lookupErr)
		if err == nil && !stopped {
			for _, sp := range plans {
				if id := sp.file.ParentSessionID; id != "" && heldSet.Contains(sp.file.SourceSystem, id) {
					w.held.Add(sp.file.SourceSystem, id)
				}
			}
		}
		l.mu.Unlock()
		if err != nil {
			return err
		}
		if stopped {
			return pool.holdingsStopped(w, blocked)
		}

		w.skipped[SkipAlreadyHeld] += held
		if err := p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
			for _, sp := range plans {
				if _, err := tx.ExecContext(ctx, `UPDATE upload_v2_groups SET ready=-1 WHERE enrollment=? AND source=? AND root=(SELECT root FROM upload_v2_stage WHERE enrollment=? AND member=?) AND ready=0`, eid, sp.file.SourceSystem, eid, sp.key); err != nil {
					return err
				}
				if slices.Contains(upload, sp) {
					if err := changeOne(ctx, tx, "UPDATE upload_v2_stage SET checked=1 WHERE enrollment=? AND member=?", eid, sp.key); err != nil {
						return err
					}
					continue
				}
				if err := changeOne(ctx, tx, `UPDATE upload_v2_stage SET checked=1,skip=?,eligible=0 WHERE enrollment=? AND member=?`, SkipAlreadyHeld, eid, sp.key); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if !p.opts.PlanFirst && (len(upload) > 0 || hasResume) {
			if err := pool.flushReady(ctx, w, false); err != nil || b.carry != nil {
				return err
			}
		}
	}
}

func (pool *reviewPool) holdingsStopped(w *routeWork, blocked ProgressEvent) error {
	ctx, p := pool.work, pool.p
	eid := w.b.project.EnrollmentID
	reason := w.b.carry.stopSkipReason
	resume := reason == SkipHoldingsFailed
	var skipped, independent int
	err := p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `WITH RECURSIVE blocked(source,root) AS (
 SELECT source,root FROM upload_v2_stage WHERE enrollment=?1 AND outstanding AND (NOT ?2 OR resume=0)
 UNION SELECT g.source,g.root FROM blocked b JOIN upload_v2_stage a ON a.enrollment=?1 AND a.source=b.source AND a.root=b.root
 JOIN upload_v2_groups g ON g.enrollment=a.enrollment AND g.dependency=a.member WHERE a.outstanding)
 UPDATE upload_v2_stage SET skip=?3,eligible=0 WHERE enrollment=?1 AND outstanding AND (source,root) IN (SELECT source,root FROM blocked)`, eid, resume, reason)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT changes()").Scan(&skipped); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE upload_v2_groups SET ready=-1 WHERE enrollment=? AND sequence=0", eid); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM upload_v2_stage WHERE enrollment=? AND outstanding", eid).Scan(&independent)
	})
	if err != nil {
		return err
	}
	p.sum.addSkippedSession(reason, skipped-blocked.Skipped)
	p.sum.ProjectIssues[w.b.carry.stopIssueIdx].Skipped = skipped
	w.skipped[reason] += skipped
	blocked.Skipped = skipped
	p.report(blocked)
	if resume && independent > 0 {
		w.b.carry = nil
		ri := p.routes[eid]
		ri.resumeOnly = true
		ri.total = pool.dispatched
	}
	return nil
}
