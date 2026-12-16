package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const stageSchema = `
CREATE TABLE IF NOT EXISTS review_stage (
 enrollment TEXT NOT NULL, member TEXT NOT NULL, source TEXT NOT NULL, root TEXT NOT NULL,
 members INTEGER NOT NULL,depth INTEGER NOT NULL, parent TEXT NOT NULL, unknown_cwds TEXT NOT NULL,
 records INTEGER NOT NULL, bytes INTEGER NOT NULL, resume INTEGER NOT NULL,
 skip TEXT NOT NULL, activity INTEGER NOT NULL, witness INTEGER NOT NULL,
 eligible INTEGER NOT NULL, digest TEXT NOT NULL, content TEXT NOT NULL,
 PRIMARY KEY(enrollment,member)
);
CREATE INDEX IF NOT EXISTS review_family ON review_stage(enrollment,source,root,depth,member);
CREATE INDEX IF NOT EXISTS review_candidates ON review_stage(enrollment,skip,resume,member);
CREATE TABLE IF NOT EXISTS review_groups (
 enrollment TEXT NOT NULL,source TEXT NOT NULL,root TEXT NOT NULL,
 activity INTEGER NOT NULL,eligible INTEGER NOT NULL,existing INTEGER NOT NULL,
 sequence INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(enrollment,source,root)
);
CREATE INDEX IF NOT EXISTS review_order ON review_groups(enrollment,eligible DESC,activity DESC,source,root);
CREATE INDEX IF NOT EXISTS review_sequence ON review_groups(enrollment,existing,sequence,source,root);
CREATE TABLE IF NOT EXISTS review_observed(source TEXT,member TEXT,reason TEXT,PRIMARY KEY(source,member));
CREATE INDEX IF NOT EXISTS review_unique_source ON review_stage(member,enrollment);
DELETE FROM review_observed;
DELETE FROM review_stage;
DELETE FROM review_groups;
`

type stagedPaths struct {
	Unknown, Recovered map[string]bool
	Required           map[string]routing.Location
}

type inventory struct {
	parents         map[string]parentRoutes
	watches         map[string]*sourceWatch
	opts            Options
	intent, request string
	sources         map[string]agents.HistorySource
	files           map[string]*familyIndex
	works           map[string]*routeWork
	states          map[string]RouteState
	report          func(ProgressEvent)
	blocked         map[string]string
	sum             *Summary
	window          time.Duration
	resumed         map[string]bool

	routes map[string]*projectInventory
}

func (p *inventory) stage(ctx context.Context, ds discoveredSource, planner *routePlanner) error {
	source := ds.src.SourceSystem()
	fam := newFamilyIndex(ds.files)
	parents := newParentRoutes(ds.files)
	p.parents[source] = parents
	claims := make(map[string]worktreeClaim)
	witnesses := make(map[string][]agents.WorktreeWitness)
	p.sources[source], p.files[source] = ds.src, fam
	consent := sourceConsentMemo(ds.src, p.opts)
	for files := range slices.Chunk(ds.files, 64) {
		scans := make([]fileScan, len(files))
		parallelPage(len(files), planner.cache.workerCount(), func(i int) {
			scans[i] = scanHistoryFile(ctx, ds.src, files[i], fam, planner.resumableKeys, planner.resolver, consent, planner.cache)
		})
		if err := p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
			stmt, err := tx.PrepareContext(ctx, `INSERT INTO review_stage VALUES(?,?,?,?,?,?,?,?,?,?,?,?,0,0,? AND (NOT ? OR EXISTS(
            SELECT 1 FROM review_members WHERE enrollment=? AND member=?)), '', '')`)
			if err != nil {
				return err
			}
			defer func() { _ = stmt.Close() }()
			for i, file := range files {
				if err := ctx.Err(); err != nil {
					return err
				}
				p.sum.DiscoveredFiles++
				scan := scans[i]
				parents.record(file.SessionID, scan)
				scan.collectWorktrees(file, claims, witnesses)
				if scan.err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					scan.skip = SkipUnreadable
					if errors.Is(scan.err, fs.ErrNotExist) {
						scan.skip = SkipMissingFile
					}
				}
				if scan.skip != "" {
					if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO review_observed VALUES(?,?,?)", source, scan.key, scan.skip); err != nil {
						return err
					}
					if scan.unreadable != "" {
						p.sum.addUnreadable(scan.unreadable)
					}
					p.sum.addSkippedSession(scan.skip, 1)
					if scan.skip == SkipActive || scan.skip == SkipUnreadable {
						p.sum.addDeferred(scan.skip, source, file.SessionID)
					}
					continue
				}
				for _, seg := range scan.segs {
					if !seg.ok {
						planner.noteUnrouted(file, scan.key, seg)
						continue
					}
					eid := seg.target.Project.EnrollmentID
					if planner.opts.blockedLegacy[eid] != nil {
						p.sum.addSkippedSegment(SkipUnreadable, 1)
						continue
					}
					cutoff := p.routes[eid].cutoff
					if (file.OutsideSince || !cutoff.IsZero() && !file.ModTime.IsZero() && file.ModTime.Before(cutoff)) && !planner.resumableByRoute[eid][scan.key] {
						continue
					}
					sp := planner.addBucketPlan(eid, seg.target.Project, scan.key, file, scan.companions, ds.src, seg.records, 0)
					if seg.requiresCheckout || file.RequiresCheckout {
						if sp.requiredCheckouts == nil {
							sp.requiredCheckouts = make(map[string]routing.Location)
						}
						sp.requiredCheckouts[seg.target.Checkout.Cwd] = seg.target.Location
					}
					if seg.target.recovered {
						if sp.recoveredCwds == nil {
							sp.recoveredCwds = map[string]bool{}
						}
						sp.recoveredCwds[seg.target.Checkout.Cwd] = true
					}
					if seg.target.Location.Kind == routing.Unknown {
						if sp.unknownCwds == nil {
							sp.unknownCwds = map[string]bool{}
						}
						sp.unknownCwds[seg.target.Checkout.Cwd] = true
					}
				}
				for eid, b := range planner.buckets {
					sp := b.sessions[scan.key]
					if sp == nil {
						continue
					}
					delete(b.sessions, scan.key)
					if p.works[eid] == nil {
						p.works[eid] = &routeWork{b: b, st: p.states[eid], skipped: map[string]int{}}
					}
					if err := p.stageMember(ctx, stmt, p.works[eid], sp, fam); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return p.opts.applyWorktreeClaims(claims, witnesses)
}

func parallelPage(size, workers int, fn func(int)) {
	var wg sync.WaitGroup
	for w := range min(workers, size) {
		wg.Go(func() {
			for i := w; i < size; i += workers {
				fn(i)
			}
		})
	}
	wg.Wait()
}

func (p *inventory) stageMember(ctx context.Context, stmt *sql.Stmt, w *routeWork, sp *routeSessionPlan, fam *familyIndex) error {
	f := sp.file
	eid := w.b.project.EnrollmentID
	root, known := fam.familyRoot(f)
	if !known {
		root = f.SessionID
	}
	parents := lineage(sp, nil)
	parent := ""
	if len(parents) > 0 {
		parent = parents[0]
		known = known && root == parents[len(parents)-1]
	}
	prev, wasFailed := w.st.IsFailed(sp.key)
	resume := w.st.IsInProgress(sp.key) || wasFailed && p.opts.RetryFailed
	skip := ""
	switch {
	case w.st.IsDone(sp.key):
		skip = SkipAlreadyDone
	case wasFailed && !p.opts.RetryFailed:
		skip = SkipFailedPreviously
		p.sum.Failed = append(p.sum.Failed, FailedSession{EnrollmentID: eid, ProjectID: w.b.project.ProjectID, ProjectLabel: w.b.label, SourceSystem: f.SourceSystem, SessionID: f.SessionID, Reason: prev.Reason, RejectedRecords: prev.RejectedRecords, FailedAt: prev.FailedAt, Previously: true})
	}
	if skip != "" {
		p.sum.addSkippedSession(skip, 1)
		w.skipped[skip]++
	}
	for _, companion := range sp.companions {
		if !companion.OneWayParent && (companion.OutsideSince || !p.routes[eid].cutoff.IsZero() && companion.ModTime.Before(p.routes[eid].cutoff)) && !w.st.IsInProgress(SessionKey(f.SourceSystem, companion.SessionID)) {
			known = false
		}
	}
	if _, db := sp.source.(agents.HistorySessionStatter); !db {
		if snap, reason := statHistoryFile(f); reason == "" {
			sp.sourceBytes = snap.size
		}
	}
	if _, err := reviewHome([16]byte{}, f.SourceSystem, root); err != nil || len(f.SessionID) > 512 {
		known = false
	}
	cwds, err := json.Marshal(stagedPaths{Unknown: sp.unknownCwds, Recovered: sp.recoveredCwds, Required: sp.requiredCheckouts})
	if err != nil {
		return err
	}
	eligible := known && skip == ""
	if wasFailed && !prev.SourceModTime.IsZero() && f.ModTime.After(prev.SourceModTime) {
		eligible = false
	}
	_, err = stmt.ExecContext(ctx, eid, sp.key, f.SourceSystem, root, len(sp.companions)+1, len(parents), parent, string(cwds), sp.records, sp.sourceBytes, resume, skip, eligible, w.st.IsInProgress(sp.key), eid, sp.key)
	return err
}

func (p *inventory) page(ctx context.Context, eid, where string, args ...any) ([]*routeSessionPlan, error) {
	var plans []*routeSessionPlan
	err := p.opts.store.read(func(_ context.Context, q queryer) error {
		rows, err := q.QueryContext(ctx, `SELECT member,source,substr(member,length(source)+2),unknown_cwds,records,bytes,digest,content,parent,resume FROM review_stage WHERE enrollment=? AND `+where, append([]any{eid}, args...)...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			sp := &routeSessionPlan{review: &reviewMember{}}
			var source, id, raw string
			if err := rows.Scan(&sp.key, &source, &id, &raw, &sp.records, &sp.sourceBytes, &sp.review.digest, &sp.review.content, &sp.review.parent, &sp.review.resume); err != nil {
				return err
			}
			var paths stagedPaths
			if err := json.Unmarshal([]byte(raw), &paths); err != nil {
				return err
			}
			sp.unknownCwds, sp.recoveredCwds = paths.Unknown, paths.Recovered
			sp.source = p.sources[source]
			sp.file = p.files[source].bySession[id]
			sp.requiredCheckouts = paths.Required
			if sp.file.RequireParentRoute {
				sp.parentRoute = p.parents[source].forEnrollment(eid)
			}
			sp.companions = p.files[source].companions(sp.file)
			plans = append(plans, sp)
		}
		return rows.Err()
	})
	return plans, err
}

func (p *inventory) holdings(ctx context.Context, w *routeWork) error {
	b := w.b
	eid := b.project.EnrollmentID
	after := ""
	for {
		plans, err := p.page(ctx, eid, `skip='' AND resume=0 AND member>? ORDER BY member LIMIT 256`, after)
		if err != nil || len(plans) == 0 {
			return err
		}
		after = plans[len(plans)-1].key
		fresh, _, skip, reason, ok, fatal := recheckRouteProject(p.opts, eid, p.opts.Now())
		if fatal != nil {
			return fatal
		}
		if !ok {
			stopRouteWithIssue(b, len(plans), skip, reason, BlockPhasePlan, p.report, p.sum)
			return nil
		}
		for _, sp := range plans {
			b.sessions[sp.key] = sp
		}
		upload, held, heldSet, _, stopped, err := filterHeldCandidates(ctx, p.opts, fresh, b, &w.st, plans, nil, false, p.report, p.blocked, p.sum)
		clear(b.sessions)
		if err != nil {
			return err
		}
		if stopped {
			return p.holdingsStopped(ctx, w, len(plans))
		}
		for _, sp := range plans {
			if id := sp.file.ParentSessionID; id != "" && heldSet.Contains(sp.file.SourceSystem, id) {
				w.held.Add(sp.file.SourceSystem, id)
			}
		}
		if held == 0 {
			continue
		}
		w.skipped[SkipAlreadyHeld] += held
		if err := p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
			for _, sp := range plans {
				if slices.Contains(upload, sp) {
					continue
				}
				if err := changeOne(ctx, tx, `UPDATE review_stage SET skip=?,eligible=0 WHERE enrollment=? AND member=?`, SkipAlreadyHeld, eid, sp.key); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
}

type reviewMember struct {
	index, total            int
	digest, content, parent string
	resume                  bool
	transfer                *familyTransfer
	seal                    func(context.Context) (bool, error)
	final                   bool
	outcome                 string
}

func (p *inventory) holdingsStopped(ctx context.Context, w *routeWork, reported int) error {
	eid := w.b.project.EnrollmentID
	reason := w.b.carry.stopSkipReason
	resume := reason == SkipHoldingsFailed
	var skipped int
	err := p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE review_stage SET skip=?,eligible=0 WHERE enrollment=? AND skip='' AND (NOT ? OR resume=0)`, reason, eid, resume)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		skipped = int(n)
		return err
	})
	if err != nil {
		return err
	}
	p.sum.addSkippedSession(reason, skipped-reported)
	p.sum.ProjectIssues[w.b.carry.stopIssueIdx].Skipped = skipped
	p.routes[eid].resumeOnly = resume
	return nil
}

func (p *inventory) summarize(ctx context.Context, w *routeWork) error {
	t := w.b.project
	eid := t.EnrollmentID
	after := ""
	type result struct {
		summary reviewSummary
		digest  string
	}
	for {
		plans, err := p.page(ctx, eid, `member>? AND (skip='' OR (skip=? AND EXISTS(SELECT 1 FROM review_members m WHERE m.enrollment=review_stage.enrollment AND m.member=review_stage.member))) ORDER BY member LIMIT 64`, after, SkipAlreadyDone)
		if err != nil || len(plans) == 0 {
			return err
		}
		after = plans[len(plans)-1].key
		results := make([]result, len(plans))
		parallelPage(len(plans), discoverWorkersFor(p.opts), func(i int) {
			sp := plans[i]
			summary, digest, err := summarizeMember(ctx, p.opts, t, sp, sp.review.parent)
			if err != nil {
				summary.loss = true
			}
			results[i] = result{summary, digest}
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := p.opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
			stmt, err := tx.PrepareContext(ctx, `UPDATE review_stage SET activity=?,witness=?,eligible=eligible AND ?,digest=?,content=? WHERE enrollment=? AND member=?`)
			if err != nil {
				return err
			}
			defer func() { _ = stmt.Close() }()
			for i, sp := range plans {
				r := results[i]
				if _, err := stmt.ExecContext(ctx, r.summary.activity, r.summary.witness, !r.summary.loss && r.digest != "", r.digest, hexChain(r.summary.chain), eid, sp.key); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
}
