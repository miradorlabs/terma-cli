package history

import (
	"context"
	"database/sql"
	"math"
	"time"

	"github.com/google/uuid"
)

const groupInventory = `
INSERT INTO review_groups(enrollment,source,root,activity,eligible,existing)
SELECT a.enrollment,a.source,a.root,max(a.activity),
 min(a.eligible) AND count(*)=max(a.members) AND max(a.witness) AND max(a.activity)>0 AND max(a.depth=0)
 AND min(a.parent='' OR EXISTS (SELECT 1 FROM review_stage b WHERE b.enrollment=a.enrollment AND b.member=a.source||':'||a.parent AND b.root=a.root))
 AND max(m.run IS NOT NULL)=0,
 max(m.run IS NOT NULL)
FROM review_stage a INDEXED BY review_family LEFT JOIN review_members m ON m.enrollment=a.enrollment AND m.member=a.member
WHERE a.enrollment=? GROUP BY a.enrollment,a.source,a.root`

const assignSlots = `
INSERT INTO review_slots(run,rank,source,root)
 SELECT ?,row_number() OVER(ORDER BY activity DESC,source,root),source,root
 FROM review_groups INDEXED BY review_order WHERE enrollment=? AND eligible=1`

const assignMembers = `
INSERT INTO review_members(run,rank,ordinal,enrollment,member,fingerprint,parent,stamp,target)
 SELECT s.run,s.rank,row_number() OVER (PARTITION BY a.source,a.root ORDER BY a.depth,a.member),
 a.enrollment,a.member,a.digest,a.parent,?,?
 FROM review_stage a INDEXED BY review_family CROSS JOIN review_slots s
 WHERE a.enrollment=? AND s.run=? AND s.source=a.source AND s.root=a.root`

func (p *inventory) freeze(ctx context.Context, w *routeWork, plan *UploadPlan) error {
	t := w.b.project
	eid := t.EnrollmentID
	ri := p.routes[eid]
	project := PlanProject{EnrollmentID: eid, ProjectID: t.ProjectID, ProjectLabel: w.b.label, SkippedSessions: w.skipped}
	ri.offset = plan.Sessions
	err := p.opts.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, groupInventory, eid); err != nil {
			return err
		}
		if ri.authority != "" && !ri.resumeOnly {
			if p.opts.RetryFailed {
				if err := p.reopenFailures(ctx, tx, eid); err != nil {
					return err
				}
			}
			if err := p.assign(ctx, tx, w); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE review_groups AS g SET existing=CASE WHEN existing=1 THEN 0 WHEN eligible=1 THEN 1 ELSE 2 END, sequence=coalesce((
   SELECT min(m.rank) FROM review_stage a INDEXED BY review_family JOIN review_members m ON m.enrollment=a.enrollment AND m.member=a.member
   WHERE a.enrollment=g.enrollment AND a.source=g.source AND a.root=g.root),0)
   WHERE enrollment=?`, eid); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(resume),0),coalesce(sum(records),0),coalesce(sum(bytes),0),
   coalesce(sum(CASE WHEN NOT EXISTS(SELECT 1 FROM review_stage b WHERE b.member=a.member AND b.enrollment<a.enrollment AND b.skip='') THEN a.bytes ELSE 0 END),0)
   FROM review_stage a WHERE enrollment=? AND skip=''`, eid).Scan(&project.Sessions, &project.ResumeSessions, &project.Records, &project.SourceBytes, &ri.total)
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

func (p *inventory) assign(ctx context.Context, tx *sql.Tx, w *routeWork) error {
	t := w.b.project
	eid := t.EnrollmentID
	ri := p.routes[eid]
	var total, excluded, existing, sequence uint64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE eligible=1),count(*) FILTER(WHERE eligible=0 AND existing=0),count(*) FILTER(WHERE existing=1)
 FROM review_groups WHERE enrollment=?`, eid).Scan(&total, &excluded, &existing); err != nil {
		return err
	}
	if total > math.MaxUint32 || excluded > math.MaxUint32 {
		return errInventory
	}
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(sequence),0) FROM review_runs WHERE project=? AND request=?`, t.ProjectID, p.request).Scan(&sequence); err != nil {
		return err
	}
	if p.opts.ReviewRequest != "" {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO review_owners(request,run)
            SELECT ?,run FROM review_runs WHERE enrollment=? AND authority=? AND intent=? AND closed=0`, p.request, eid, ri.authority, p.intent); err != nil {
			return err
		}
		var continuing bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_owners o JOIN review_runs r USING(run) WHERE o.request=? AND r.enrollment=?)`, p.request, eid).Scan(&continuing); err != nil {
			return err
		}
		if continuing && total == 0 {
			return nil
		}
	}
	if total == 0 && (p.resumed[eid] || sequence > 0 || existing > 0 && p.opts.ReviewRequest == "") {
		return nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	run := id.String()
	if err := changeOne(ctx, tx, `INSERT INTO review_runs(run,request,intent,enrollment,project,authority,sources,cutoff,sequence,total,excluded,remaining)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, run, p.request, p.intent, eid, t.ProjectID, ri.authority, ri.sources, ri.cutoff.UTC().Format(time.RFC3339Nano), sequence+1, total, excluded, total); err != nil {
		return err
	}
	if total == 0 {
		return closeReady(ctx, tx, run, p.opts.Now())
	}
	if _, err := tx.ExecContext(ctx, assignSlots, run, eid); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, assignMembers, p.opts.Version, TargetChunkBytes, eid, run)
	return err
}
