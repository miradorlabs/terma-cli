package history

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type reviewGroup struct {
	category, sequence int
	source, root       string
	count, offset      int
}

func (p *inventory) nextGroups(ctx context.Context, eid string, after reviewGroup) ([]reviewGroup, error) {
	var gs []reviewGroup
	offset := after.offset + after.count
	err := p.opts.store.read(func(_ context.Context, q queryer) error {
		rows, err := q.QueryContext(ctx, `SELECT g.existing,g.sequence,g.source,g.root,
  (SELECT count(*) FROM review_stage a INDEXED BY review_family WHERE a.enrollment=g.enrollment AND a.source=g.source AND a.root=g.root AND a.skip='')
  FROM review_groups g INDEXED BY review_sequence
  WHERE enrollment=? AND (existing,sequence,source,root)>(?,?,?,?)
  ORDER BY existing,sequence,source,root LIMIT 64`, eid, after.category, after.sequence, after.source, after.root)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			g := reviewGroup{offset: offset}
			if err := rows.Scan(&g.category, &g.sequence, &g.source, &g.root, &g.count); err != nil {
				return err
			}
			offset += g.count
			gs = append(gs, g)
		}
		return rows.Err()
	})
	return gs, err
}

func (p *inventory) send(ctx context.Context, w *routeWork) error {
	eid := w.b.project.EnrollmentID
	q := newSessionQueue(p.opts, w, p.window, p.report, p.blocked, p.sum)
	q.held = w.held
	ri := p.routes[eid]
	after := reviewGroup{category: -1, offset: ri.offset}

	for {
		groups, err := p.nextGroups(ctx, eid, after)
		if err != nil {
			return err
		}
		if len(groups) == 0 {
			break
		}
		work, cancel := context.WithCancelCause(ctx)
		var mu sync.Mutex
		var wg sync.WaitGroup
		var stop *routeStop
		var fatal error
		completed := 0
		jobs := make(chan reviewGroup, len(groups))
		for _, g := range groups {
			if g.count > 0 {
				jobs <- g
			}
		}
		close(jobs)
		for range min(max(p.opts.Workers, 1), len(groups)) {
			wg.Go(func() {
				for g := range jobs {
					if work.Err() != nil {
						return
					}
					n, s, err := p.uploadFamily(work, q, g)
					mu.Lock()
					completed += n
					if err != nil && fatal == nil && (!errors.Is(err, context.Canceled) || work.Err() == nil) {
						fatal = err
						cancel(errWorkerStopped)
					}
					if s != nil && stop == nil {
						stop = s
						cancel(errWorkerStopped)
					}
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		cancel(nil)
		if fatal != nil {
			return fatal
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if stop != nil {
			q.l.stopRoute(ri.total-(after.offset+after.count-ri.offset)-completed, stop)
			if !stop.settled && !stop.terminal {
				return nil
			}
			return p.completePass(ctx, w, true)
		}
		after = groups[len(groups)-1]
	}
	return p.completePass(ctx, w, false)
}

func (p *inventory) uploadFamily(ctx context.Context, q sessionQueue, g reviewGroup) (int, *routeStop, error) {
	eid := q.l.b.project.EnrollmentID
	plans, err := p.page(ctx, eid, `source=? AND root=? AND skip='' ORDER BY depth,member`, g.source, g.root)
	if err != nil {
		return 0, nil, err
	}
	if len(plans) != g.count {
		return 0, nil, errInventory
	}
	q.queue = plans
	last := -1
	for i, sp := range plans {
		sp.overall = g.offset + i + 1
		sp.review.index = sp.overall - p.routes[eid].offset
		sp.review.total = p.routes[eid].total
		if sp.review.content != hexChain([32]byte{}) {
			last = i
		}
	}
	for i, sp := range plans {
		f, err := p.opts.store.transfer(ctx, eid, sp.key)
		if err != nil {
			return i, nil, err
		}
		if f != nil && !f.lost {
			valid, err := p.compatible(ctx, eid, g, f)
			if err != nil {
				return i, nil, err
			}
			if !valid && i == 0 {
				valid, err = p.restart(ctx, q, f, plans)
				if err != nil {
					return i, nil, err
				}
			}
			if !valid {
				if err := f.retire(); err != nil {
					return i, nil, err
				}
			}
			sp.review.transfer = f
			sp.review.final = i == last
			sp.review.seal = func(ctx context.Context) (bool, error) { return p.validate(ctx, eid, g, f) }
		}
		stop, err := q.upload(ctx, i)
		if err != nil {
			return i, nil, err
		}
		if stop != nil {
			if stop.settled {
				i++
			}
			return i, stop, nil
		}
		if f != nil {
			p.opts.pump.signal()
		}
		if reason := sp.review.outcome; reason != "" {
			if err := p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
				return changeOne(ctx, tx, "UPDATE review_stage SET skip=? WHERE enrollment=? AND member=?", reason, eid, sp.key)
			}); err != nil {
				return i, nil, err
			}
		}
	}
	return len(plans), nil, nil
}

func (p *inventory) compatible(ctx context.Context, eid string, g reviewGroup, f *familyTransfer) (bool, error) {
	var ok bool
	err := p.opts.store.read(func(_ context.Context, q queryer) error {
		return q.QueryRowContext(ctx, `SELECT r.authority=? AND s.source=? AND s.root=? AND
   (SELECT count(*) FROM review_stage WHERE enrollment=? AND source=s.source AND root=s.root)=count(*) AND
   min(a.member IS NOT NULL AND m.fingerprint=a.digest AND m.parent=a.parent AND m.stamp=? AND m.target=?
   AND ((m.result=0 AND a.skip='' AND m.acked=coalesce(c.acked_chunks,0) AND m.chain=coalesce(c.acked_chain_hash,'')) OR (m.result=? AND (a.skip='' OR a.skip=?))))
   FROM review_members m JOIN review_slots s USING(run,rank) JOIN review_runs r USING(run)
   LEFT JOIN review_stage a ON a.enrollment=m.enrollment AND a.member=m.member
   LEFT JOIN sessions c ON c.enrollment=m.enrollment AND c.session_key=m.member
   WHERE m.run=? AND m.rank=?`, p.routes[eid].authority, g.source, g.root, eid, p.opts.Version, TargetChunkBytes, untracked, SkipAlreadyDone, f.run, f.rank).Scan(&ok)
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
		if !sourceConsented(sp.source, p.opts, t.Policy.Global()) || !sp.stillMissing(ctx, p.opts.worktrees) {
			return false, ctx.Err()
		}
		snap, reason, err := statSession(ctx, sp.source, sp.file, sp.companions)
		if err != nil || reason != "" || snapshotActive(now, snap, p.window) {
			return false, err
		}
		summary, digest, err := summarizeMember(ctx, p.opts, t, sp, sp.review.parent)
		if err != nil || summary.loss || digest != sp.review.digest {
			return false, ctx.Err()
		}
	}
	if p.opts.ReviewAllowed != nil && !p.opts.ReviewAllowed() {
		return false, nil
	}
	return p.sameFamily(ctx, g, plans), ctx.Err()
}

func (p *inventory) sameFamily(ctx context.Context, g reviewGroup, plans []*routeSessionPlan) bool {
	if len(plans) == 0 {
		return false
	}
	root := plans[0].file
	if len(plans) != len(plans[0].companions)+1 {
		return false
	}
	if len(root.WatchDirs) > 0 {
		return true
	}
	src := p.sources[g.source]
	if p.watches[g.source].unchanged() {
		return true
	}
	if local, ok := src.(interface{ SelfContainedHistory() bool }); ok && local.SelfContainedHistory() {
		return true
	}
	opts := agents.HistoryDiscoverOptions{Verify: true, Since: p.opts.Since, Now: p.opts.Now(), ActiveWindow: p.window}
	if local, ok := src.(interface {
		RecheckHistoryFamily(context.Context, agents.HistoryFile, []agents.HistoryFile) bool
	}); ok && local.RecheckHistoryFamily(ctx, root, plans[0].companions) {
		return true
	}
	if single, ok := src.(interface {
		RecheckSingleHistory(context.Context, agents.HistoryFile, agents.HistoryDiscoverOptions) bool
	}); ok && len(plans) == 1 && single.RecheckSingleHistory(ctx, root, opts) {
		return true
	}
	files, err := src.DiscoverHistory(ctx, opts)
	if err != nil {
		return false
	}
	expected := p.files[g.source]
	count := 0
	for _, file := range files {
		if ctx.Err() != nil {
			return false
		}
		if file.OneWayParent && file.SessionID != g.root {
			continue
		}
		if file.SessionID != g.root && file.ParentSessionID == "" {
			continue
		}
		cur, ok := expected.familyRoot(file)
		if !ok || cur != g.root {
			continue
		}
		old, seen := expected.bySession[file.SessionID]
		if !seen || file.Active || file.CompanionReadError != "" || !sameDiscovery(old, file) {
			return false
		}
		count++
	}
	return count == len(plans)
}

func sameDiscovery(a, b agents.HistoryFile) bool {
	a.ModTime, b.ModTime = time.Time{}, time.Time{}
	return reviewHash(a) == reviewHash(b)
}
