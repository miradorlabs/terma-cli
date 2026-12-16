//go:build historyupload_qa

package history

import (
	"context"
	"database/sql"
	"errors"
	"math"
)

type reviewGroup struct {
	source, root         string
	count, offset, total int
}

type groupResult struct {
	stop *routeStop
	err  error
}

type reviewPool struct {
	p                  *inventory
	q                  sessionQueue
	work               context.Context
	cancel             context.CancelCauseFunc
	done               chan groupResult
	active, dispatched int
	stop               *routeStop
	fatal              error
}

func (p *inventory) newPool(ctx context.Context, w *routeWork) *reviewPool {
	work, cancel := context.WithCancelCause(ctx)
	q := newSessionQueue(p.opts, w, p.window, p.report, p.blocked, p.sum)
	q.held = w.held
	return &reviewPool{p: p, q: q, work: work, cancel: cancel, done: make(chan groupResult, max(p.opts.Workers, 1))}
}

func (pool *reviewPool) nextGroups() ([]reviewGroup, error) {
	ctx := pool.work
	eid := pool.q.l.b.project.EnrollmentID
	ri := pool.p.routes[eid]
	offset := ri.offset + pool.dispatched
	var gs []reviewGroup
	err := pool.p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT g.source,g.root,
 (SELECT count(*) FROM upload_v2_stage a INDEXED BY upload_v2_family WHERE a.enrollment=g.enrollment AND a.source=g.source AND a.root=g.root AND a.outstanding)
 FROM upload_v2_groups g INDEXED BY upload_v2_queue
 WHERE g.enrollment=? AND g.queued=0 AND g.sequence>0 AND (g.dependency='' OR NOT EXISTS(
 SELECT 1 FROM upload_v2_stage p WHERE p.enrollment=g.enrollment AND p.member=g.dependency AND p.outstanding))
 ORDER BY g.sequence LIMIT 64`, eid)
		if err != nil {
			return err
		}
		for rows.Next() {
			g := reviewGroup{offset: offset, total: ri.total}
			if err := rows.Scan(&g.source, &g.root, &g.count); err != nil {
				_ = rows.Close()
				return err
			}
			offset += g.count
			gs = append(gs, g)
		}
		if err := closeRows(rows); err != nil {
			return err
		}
		for _, g := range gs {
			if err := changeOne(ctx, tx, "UPDATE upload_v2_groups SET queued=1 WHERE enrollment=? AND source=? AND root=?", eid, g.source, g.root); err != nil {
				return err
			}
		}
		return nil
	})
	return gs, err
}

func (pool *reviewPool) receive() {
	result := <-pool.done
	pool.active--
	if result.stop != nil && pool.stop == nil {
		pool.stop = result.stop
	}
	if err := result.err; err != nil && pool.fatal == nil && (!errors.Is(err, context.Canceled) || pool.work.Err() == nil) {
		pool.fatal = err
	}
}

func (pool *reviewPool) feed(final bool) error {
	ri := pool.p.routes[pool.q.l.b.project.EnrollmentID]
	for pool.work.Err() == nil && pool.dispatched < ri.total {
		groups, err := pool.nextGroups()
		if err != nil {
			return err
		}
		if len(groups) == 0 {
			if !final {
				return nil
			}
			if pool.active == 0 {
				return errInventory
			}
			pool.receive()
			continue
		}
		for _, g := range groups {
			if pool.active == cap(pool.done) {
				pool.receive()
			}
			if err := pool.work.Err(); err != nil {
				return err
			}
			pool.active++
			pool.dispatched += g.count
			go func() {
				stop, err := pool.p.uploadFamily(pool.work, pool.q, g)
				if stop != nil || err != nil {
					pool.cancel(errWorkerStopped)
				}
				pool.done <- groupResult{stop, err}
			}()
		}
	}
	return pool.work.Err()
}

func (pool *reviewPool) wait() {
	for pool.active > 0 {
		pool.receive()
	}
}

func (pool *reviewPool) finish(ctx context.Context, err error) error {
	if err != nil {
		pool.cancel(err)
	}
	pool.wait()
	pool.cancel(nil)
	if pool.fatal != nil {
		return pool.fatal
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	if pool.stop == nil {
		return err
	}
	var remaining int
	l := pool.q.l
	if err := pool.p.opts.store.read(func(_ context.Context, q queryer) error {
		return q.QueryRowContext(ctx, "SELECT count(*) FROM upload_v2_stage WHERE enrollment=? AND outstanding", l.b.project.EnrollmentID).Scan(&remaining)
	}); err != nil {
		return err
	}
	l.stopRoute(remaining, pool.stop)
	return nil
}

func (p *inventory) send(ctx context.Context, w *routeWork) error {
	pool := p.newPool(ctx, w)
	return pool.finish(ctx, pool.feed(true))
}

func (p *inventory) uploadFamily(ctx context.Context, q sessionQueue, g reviewGroup) (*routeStop, error) {
	eid := q.l.b.project.EnrollmentID
	plans, err := p.page(ctx, eid, `source=? AND root=? AND outstanding ORDER BY depth,member`, g.source, g.root)
	if err != nil {
		return nil, err
	}
	if len(plans) != g.count {
		return nil, errInventory
	}
	q.queue = plans
	last := -1
	for i, sp := range plans {
		sp.overall = g.offset + i + 1
		sp.review.index = sp.overall - p.routes[eid].offset
		sp.review.total = g.total
		if sp.review.content != "" {
			last = i
		}
	}
	for i, sp := range plans {
		f, err := p.opts.store.transfer(ctx, eid, sp.key)
		if err != nil {
			return nil, err
		}
		if f != nil && !f.lost {
			valid, err := p.compatible(ctx, eid, g, f)
			if err != nil {
				return nil, err
			}
			if !valid && i == 0 {
				valid, err = p.restart(ctx, q, f, plans)
				if err != nil {
					return nil, err
				}
			}
			if !valid {
				if err := f.retire(); err != nil {
					return nil, err
				}
			}
			sp.review.transfer = f
			sp.review.final = i == last
			sp.review.seal = func(ctx context.Context) (bool, error) { return p.validate(ctx, eid, g, f) }
		}
		stop, err := q.upload(ctx, i)
		if err != nil {
			return nil, err
		}
		if stop != nil {
			return stop, nil
		}
		if f != nil {
			p.pump.signal()
		}
		if reason := sp.review.outcome; reason != "" {
			if err := p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
				return changeOne(ctx, tx, "UPDATE upload_v2_stage SET skip=? WHERE enrollment=? AND member=?", reason, eid, sp.key)
			}); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}

func (p *inventory) compatible(ctx context.Context, eid string, g reviewGroup, f *familyTransfer) (bool, error) {
	var ok bool
	err := p.opts.store.read(func(_ context.Context, q queryer) error {
		return q.QueryRowContext(ctx, `SELECT r.authority=? AND r.generation=? AND s.source=? AND s.root=? AND
   (SELECT count(*) FROM upload_v2_stage WHERE enrollment=? AND source=s.source AND root=s.root)=count(*) AND
   min(a.member IS NOT NULL AND a.eligible=1 AND m.fingerprint=a.digest AND m.parent=a.parent AND m.stamp=? AND m.target=?
   AND ((m.result=0 AND a.skip='' AND m.acked=coalesce(c.acked_chunks,0) AND m.chain=coalesce(c.acked_chain_hash,'')) OR (m.result=? AND (a.skip='' OR a.skip=?))))
   FROM upload_v2_members m JOIN upload_v2_slots s USING(run,rank) JOIN upload_v2_runs r USING(run)
   LEFT JOIN upload_v2_stage a ON a.enrollment=m.enrollment AND a.member=m.member
   LEFT JOIN sessions c ON c.enrollment=m.enrollment AND c.session_key=m.member
   WHERE m.run=? AND m.rank=?`, p.routes[eid].authority, reviewHash(p.opts.ReviewGeneration), g.source, g.root, eid, p.opts.Version, TargetChunkBytes, untracked, SkipAlreadyDone, f.run, f.rank).Scan(&ok)
	})
	return ok, err
}

func (p *inventory) validate(ctx context.Context, eid string, g reviewGroup, f *familyTransfer) (bool, error) {
	if ok, err := p.compatible(ctx, eid, g, f); !ok || err != nil {
		return false, err
	}
	plans, err := p.page(ctx, eid, "source=? AND root=? ORDER BY depth,member", g.source, g.root)
	if err != nil {
		return false, err
	}
	now := p.opts.Now()
	state, t, _, _, ok, err := recheckRouteProject(p.opts, eid, now)
	if err != nil || !ok || p.opts.authority(state, t) != p.routes[eid].authority {
		return false, err
	}
	for _, sp := range plans {
		if !sourceConsented(sp.source, p.opts, t.Policy.Global()) || !sp.routeEvidenceValid(ctx, p.opts.worktrees) {
			return false, ctx.Err()
		}
		snap, reason, err := statSession(ctx, sp.source, sp.file, sp.companions)
		if err != nil || reason != "" || snapshotActive(now, snap, p.window) {
			return false, err
		}
		if !sp.currentInput(ctx, p.opts, eid, nil) {
			return false, ctx.Err()
		}
	}
	return p.opts.ReviewAllowed() && len(plans) == 1, ctx.Err()
}

func (p *inventory) restart(ctx context.Context, q sessionQueue, f *familyTransfer, plans []*routeSessionPlan) (bool, error) {
	if f.possible || f.lost || f.part.attempt == math.MaxUint32 {
		return false, nil
	}
	l := q.l
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, sp := range plans {
		mod := l.st.resumeModTime(sp.key)
		if !mod.IsZero() && sp.file.ModTime.After(mod) {
			return false, nil
		}
	}
	eid := l.b.project.EnrollmentID
	var ok bool
	err := p.opts.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT count(*)=? AND min(
   a.member IS NOT NULL AND m.result=0 AND r.authority=? AND r.generation=? AND s.lost=0 AND s.terminal=0 AND s.possible=0 AND
   a.source=s.source AND a.root=s.root AND a.parent=m.parent AND a.skip='' AND a.digest<>'' AND
   a.eligible=1 AND m.acked=coalesce(c.acked_chunks,0) AND m.chain=coalesce(c.acked_chain_hash,'')
  ) AND coalesce(max(a.witness),0) AND coalesce(max(a.digest<>m.fingerprint OR m.stamp<>?),0)
  FROM upload_v2_members m JOIN upload_v2_slots s USING(run,rank) JOIN upload_v2_runs r USING(run)
  LEFT JOIN upload_v2_stage a ON a.enrollment=m.enrollment AND a.member=m.member
  LEFT JOIN sessions c ON c.enrollment=m.enrollment AND c.session_key=m.member
  WHERE m.run=? AND m.rank=?`, len(plans), p.routes[eid].authority, reviewHash(p.opts.ReviewGeneration), p.opts.Version, f.run, f.rank).Scan(&ok)
		if err != nil || !ok {
			return err
		}
		if err := changeOne(ctx, tx, `UPDATE upload_v2_slots SET attempt=attempt+1,prefix=zeroblob(32),pending_chain=NULL,chunk=0,witness=0,pending_key='',pending_path='',pending_hash='' WHERE run=? AND rank=? AND result=0`, f.run, f.rank); err != nil {
			return err
		}
		for _, sp := range plans {
			if err := changeOne(ctx, tx, `UPDATE upload_v2_members SET fingerprint=?,stamp=?,acked=0,chain='' WHERE run=? AND rank=? AND member=?`, sp.review.digest, p.opts.Version, f.run, f.rank, sp.key); err != nil {
				return err
			}
			if err := changeOne(ctx, tx, "UPDATE upload_v2_frontier SET digest=? WHERE run=? AND member=? AND assigned=1", sp.review.digest, f.run, sp.key); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET acked_chunks=0,acked_chain_hash='',stamp_version=?,chunk_target_bytes=? WHERE enrollment=? AND session_key=? AND state='in_progress'`, p.opts.Version, TargetChunkBytes, eid, sp.key); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || !ok {
		return false, err
	}
	for _, sp := range plans {
		if rec, ok := l.st.InProgress[sp.key]; ok {
			rec.AckedChunks, rec.AckedChainHash, rec.StampVersion, rec.ChunkTargetBytes = 0, "", p.opts.Version, TargetChunkBytes
			l.st.InProgress[sp.key] = rec
		}
	}
	f.part.chain = [32]byte{}
	f.part.attempt++
	f.part.chunk = 0
	f.hash, f.key, f.path, f.witness = "", "", "", false
	return true, nil
}
