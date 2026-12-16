//go:build historyupload_qa

package history

import (
	"context"
	"database/sql"
	"math"
)

func (p *inventory) stageFrontier(ctx context.Context, eid string) error {
	ri := p.routes[eid]
	return p.opts.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		for source, run := range ri.runs {
			var staged bool
			if err := tx.QueryRowContext(ctx, "SELECT staged FROM upload_v2_runs WHERE run=?", run).Scan(&staged); err != nil {
				return err
			}
			if !staged {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO upload_v2_frontier(run,member,root,digest)
 SELECT ?,a.member,a.root,a.digest FROM upload_v2_stage a WHERE enrollment=? AND source=? AND a.skip<>?
 AND NOT EXISTS(SELECT 1 FROM upload_v2_members m WHERE m.enrollment=a.enrollment AND m.member=a.member)`, run, eid, source, SkipFailedPreviously); err != nil {
					return err
				}
				if !p.incomplete[source] {
					if err := changeOne(ctx, tx, "UPDATE upload_v2_runs SET staged=1 WHERE run=?", run); err != nil {
						return err
					}
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM upload_v2_stage AS a WHERE enrollment=? AND source=?
 AND NOT EXISTS(SELECT 1 FROM upload_v2_frontier f WHERE f.run=? AND f.member=a.member AND f.root=a.root AND f.excluded=0)
 AND NOT EXISTS(SELECT 1 FROM upload_v2_members m JOIN upload_v2_runs r USING(run) WHERE m.enrollment=a.enrollment AND m.member=a.member AND r.authority=? AND r.closed=0)`, eid, source, run, ri.authority); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE upload_v2_stage AS a SET eligible=0 WHERE enrollment=? AND source=? AND EXISTS(SELECT 1 FROM upload_v2_frontier f WHERE f.run=? AND f.assigned=0 AND f.member=a.member AND f.digest<>a.digest)`, eid, source, run); err != nil {
				return err
			}
			var missing bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM upload_v2_frontier f WHERE run=? AND excluded=0 AND assigned=0 AND NOT EXISTS(SELECT 1 FROM upload_v2_stage a WHERE a.enrollment=? AND a.member=f.member AND a.root=f.root))`, run, eid).Scan(&missing); err != nil {
				return err
			}
			if missing {
				p.incomplete[source] = true
			}
			if _, err := tx.ExecContext(ctx, `UPDATE upload_v2_stage AS a SET eligible=0 WHERE enrollment=? AND source=? AND resume=1
 AND NOT EXISTS(SELECT 1 FROM upload_v2_members m WHERE m.enrollment=a.enrollment AND m.member=a.member)`, eid, source); err != nil {
				return err
			}
			if !p.incomplete[source] {
				if err := refreshGeneration(ctx, tx, run, eid, reviewHash(p.opts.ReviewGeneration)); err != nil {
					return err
				}
			} else if p.opts.PlanFirst && !staged {
				if _, err := tx.ExecContext(ctx, "UPDATE upload_v2_stage SET eligible=0 WHERE enrollment=? AND source=?", eid, source); err != nil {
					return err
				}
			}
		}
		if p.opts.RetryFailed {
			if err := p.reopenFailures(ctx, tx, eid); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO upload_v2_groups(enrollment,source,root,activity,resume,ready,previous,dependency)
 SELECT a.enrollment,a.source,a.root,max(activity),max(a.resume),-1,min(m.rank),max(a.dependency)
 FROM upload_v2_stage a LEFT JOIN upload_v2_members m ON m.enrollment=a.enrollment AND m.member=a.member
 WHERE a.enrollment=? GROUP BY a.enrollment,a.source,a.root`, eid)
		return err
	})
}

const resolveGroups = `UPDATE upload_v2_groups AS g SET (ready,activity,resume)=(
 SELECT CASE WHEN min(checked)=1 AND max(outstanding)=0 THEN 2 ELSE min(checked) END,coalesce(max(activity) FILTER(WHERE skip=''),0),coalesce(max(resume) FILTER(WHERE skip=''),0)
 FROM upload_v2_stage a INDEXED BY upload_v2_family WHERE a.enrollment=g.enrollment AND a.source=g.source AND a.root=g.root
 ) WHERE enrollment=? AND ready=-1`

const numberGroups = `WITH ordered AS MATERIALIZED (
 SELECT g.rowid AS id,row_number() OVER(ORDER BY g.previous IS NULL,g.previous,g.resume DESC,g.activity DESC,g.source,g.root) AS n
 FROM upload_v2_groups g INDEXED BY upload_v2_number
 WHERE g.enrollment=?1 AND g.ready=1 AND g.sequence=0
 AND (g.previous IS NOT NULL OR NOT coalesce((
 SELECT (b.resume,b.activity,b.root<g.root)>(g.resume,g.activity,0)
 FROM upload_v2_groups b INDEXED BY upload_v2_order
 WHERE b.enrollment=g.enrollment AND b.ready=0 AND b.source=g.source
 ORDER BY b.resume DESC,b.activity DESC,b.root LIMIT 1),0)))
 UPDATE upload_v2_groups AS g SET sequence=?2+o.n FROM ordered AS o WHERE g.rowid=o.id`

const assignSlots = `INSERT INTO upload_v2_slots(run,rank,source,root,lost)
 SELECT ?1,?2+row_number() OVER(ORDER BY g.sequence),g.source,g.root,
 NOT (min(a.eligible) AND count(*)=1 AND max(a.members)=1 AND max(a.depth)=0)
 FROM upload_v2_groups g INDEXED BY upload_v2_sequence CROSS JOIN upload_v2_stage a INDEXED BY upload_v2_family USING(enrollment,source,root)
 WHERE g.enrollment=?3 AND g.source=?4 AND g.sequence>?5 AND g.previous IS NULL
 GROUP BY g.source,g.root`

const assignMembers = `INSERT INTO upload_v2_members(run,rank,ordinal,enrollment,member,fingerprint,parent,stamp,target)
 SELECT s.run,s.rank,row_number() OVER (PARTITION BY a.source,a.root ORDER BY a.depth,a.member),
 a.enrollment,a.member,a.digest,a.parent,?,?
 FROM upload_v2_slots s CROSS JOIN upload_v2_stage a INDEXED BY upload_v2_family
 WHERE a.enrollment=? AND s.run=? AND s.rank>? AND s.source=a.source AND s.root=a.root AND a.skip=''`

func (p *inventory) assign(ctx context.Context, tx *sql.Tx, eid, source, run string, after int, final bool) error {
	var total uint64
	if err := tx.QueryRowContext(ctx, "SELECT total FROM upload_v2_runs WHERE run=?", run).Scan(&total); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, assignSlots, run, total, eid, source, after)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if total+uint64(n) > math.MaxUint32 {
		return errInventory
	}
	if n > 0 {
		if _, err := tx.ExecContext(ctx, assignMembers, p.opts.Version, TargetChunkBytes, eid, run, total); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE upload_v2_frontier AS f SET assigned=1 WHERE run=?1 AND member IN (
 SELECT a.member FROM upload_v2_slots s CROSS JOIN upload_v2_stage a INDEXED BY upload_v2_family
 WHERE s.run=?1 AND s.rank>?2 AND a.enrollment=?3 AND a.source=s.source AND a.root=s.root)`, run, total, eid); err != nil {
			return err
		}
	}
	if !final {
		if n == 0 {
			return nil
		}
		return changeOne(ctx, tx, "UPDATE upload_v2_runs SET total=total+?, remaining=remaining+?, fixed=0 WHERE run=? AND closed=0", n, n, run)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE upload_v2_frontier AS f SET excluded=1 WHERE run=? AND assigned=0 AND excluded=0
 AND EXISTS(SELECT 1 FROM upload_v2_groups g WHERE g.enrollment=? AND g.source=? AND g.root=f.root AND g.ready>0)
 AND NOT EXISTS(SELECT 1 FROM upload_v2_stage a INDEXED BY upload_v2_family WHERE a.enrollment=? AND a.source=? AND a.root=f.root AND a.skip NOT IN (?,?))`, run, eid, source, eid, source, SkipAlreadyDone, SkipAlreadyHeld); err != nil {
		return err
	}
	if err := changeOne(ctx, tx, `UPDATE upload_v2_runs SET total=total+?,remaining=remaining+?,excluded=(SELECT count(DISTINCT root) FROM upload_v2_frontier WHERE run=? AND excluded=1),exhausted=exhausted OR (staged AND ?) WHERE run=? AND closed=0`, n, n, run, !p.incomplete[source], run); err != nil {
		return err
	}
	return closeReady(ctx, tx, run, p.opts.Now())
}

func (pool *reviewPool) flushReady(ctx context.Context, w *routeWork, final bool) error {
	p := pool.p
	eid := w.b.project.EnrollmentID
	ri := p.routes[eid]
	fresh, cur, skip, reason, ok, err := recheckRouteProject(p.opts, eid, p.opts.Now())
	if err != nil {
		return err
	}
	if !ok || p.opts.authority(fresh, cur) != ri.authority || !p.opts.ReviewAllowed() {
		pool.wait()
		stopRouteWithIssue(w.b, 0, skip, reason, BlockPhasePlan, p.report, p.sum)
		return nil
	}
	err = p.opts.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		var after int
		if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(sequence),0) FROM upload_v2_groups WHERE enrollment=?", eid).Scan(&after); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, resolveGroups, eid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, numberGroups, eid, after); err != nil {
			return err
		}
		for source, run := range ri.runs {
			if err := p.assign(ctx, tx, eid, source, run, after, final); err != nil {
				return err
			}
		}
		var added int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM upload_v2_groups g INDEXED BY upload_v2_sequence CROSS JOIN upload_v2_stage a INDEXED BY upload_v2_family USING(enrollment,source,root) WHERE g.enrollment=? AND g.sequence>? AND a.outstanding`, eid, after).Scan(&added); err != nil {
			return err
		}
		ri.total += added
		return nil
	})
	if err != nil {
		return err
	}
	p.pump.signal()
	return nil
}
func (p *inventory) addPlan(ctx context.Context, w *routeWork, plan *UploadPlan) error {
	t := w.b.project
	eid := t.EnrollmentID
	ri := p.routes[eid]
	project := PlanProject{EnrollmentID: eid, ProjectID: t.ProjectID, ProjectLabel: w.b.label, SkippedSessions: w.skipped}
	ri.offset = plan.Sessions
	err := p.opts.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(resume),0),coalesce(sum(records),0),coalesce(sum(bytes),0),
   coalesce(sum(CASE WHEN NOT EXISTS(SELECT 1 FROM upload_v2_stage b WHERE b.member=a.member AND b.enrollment<a.enrollment AND b.skip='') THEN a.bytes ELSE 0 END),0)
   FROM upload_v2_stage a WHERE enrollment=? AND skip=''`, eid).Scan(&project.Sessions, &project.ResumeSessions, &project.Records, &project.SourceBytes, &ri.total)
		if err != nil {
			return err
		}
		plan.SourceBytes += int64(ri.total)
		ri.total = project.Sessions
		return nil
	})
	if err != nil {
		return err
	}
	for reason, n := range w.skipped {
		plan.SkippedSessions[reason] += n
	}
	plan.Sessions += project.Sessions
	plan.ResumeSessions += project.ResumeSessions
	plan.Records += project.Records
	if project.Sessions > 0 || len(w.skipped) > 0 {
		plan.Projects = append(plan.Projects, project)
	}
	if project.Sessions > 0 {
		p.sum.Planned = append(p.sum.Planned, RoutePlan{EnrollmentID: eid, ProjectID: t.ProjectID, ProjectLabel: w.b.label, Sessions: project.Sessions, ResumeSessions: project.ResumeSessions, Records: project.Records})
	}
	return nil
}
