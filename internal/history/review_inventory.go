//go:build historyupload_qa

package history

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type projectInventory struct {
	authority     string
	runs          map[string]string
	total, offset int
	cutoff        time.Time
	resumeOnly    bool
	queue         *sessionQueue
	after         reviewGroup
}

func (o Options) authority(st routing.State, t routing.Project) string {
	if st.StateID != o.State.StateID || st.ConsentGeneration != o.State.ConsentGeneration || o.ServerKey || o.EndpointFor == nil || o.UserIDFor == nil || st.Account != o.Account || st.Profile != o.Profile || t.AuthURL != o.AuthURL || t.OrganizationID == "" || t.ProjectID == "" {
		return ""
	}
	endpoint := o.EndpointFor(t.ProjectID)
	user := o.UserIDFor(t, endpoint)
	if endpoint == "" || user == "" {
		return ""
	}
	routes := make([]string, 0, len(st.Projects))
	now := o.Now()
	for _, project := range st.Projects {
		state := project.StateAt(now)
		project.Policy.FetchedAt = time.Time{}
		routes = append(routes, reviewHash(project.EnrollmentID, project.OrganizationID, project.ProjectID, project.AuthURL, project.Personal, project.Epoch, state, project.Policy))
	}
	return reviewHash(st.StateID, st.ConsentGeneration, st.Account, st.Profile, t.EnrollmentID, routes, user, endpoint)
}

func (p *inventory) start(ctx context.Context, planner *routePlanner) error {
	o := &p.opts
	if err := o.store.initReview(); err != nil {
		return err
	}
	names := make([]string, 0, len(o.Sources))
	for _, src := range o.Sources {
		if !reviewSource(src.SourceSystem()) {
			return errInventory
		}
		names = append(names, src.SourceSystem())
		p.sources[src.SourceSystem()] = src
		p.incomplete[src.SourceSystem()] = true
	}
	slices.Sort(names)
	var bindings []string
	for _, t := range o.State.Projects {
		eid := t.EnrollmentID
		ri := &projectInventory{authority: o.authority(o.State, t), runs: map[string]string{}, cutoff: o.Since}
		p.routes[eid] = ri
		if ri.authority == "" && o.blockedLegacy[eid] == nil {
			p.sum.ProjectIssues = append(p.sum.ProjectIssues, ProjectIssue{EnrollmentID: eid, ProjectID: t.ProjectID, ProjectLabel: planner.labelFor(t), Reason: "history upload requires the current project identity"})
		}
		if ri.authority == "" || o.blockedLegacy[eid] != nil {
			continue
		}
		for _, name := range names {
			if sourceConsented(p.sources[name], *o, t.Policy.Global()) {
				ri.runs[name] = ""
				bindings = append(bindings, reviewHash(ri.authority, name))
			}
		}
	}
	o.reviewAuthority = func(st routing.State, t routing.Project) bool {
		ri := p.routes[t.EnrollmentID]
		return ri != nil && ri.authority != "" && o.authority(st, t) == ri.authority
	}
	slices.Sort(bindings)
	p.intent = reviewHash(o.Account, o.Profile, o.AuthURL, names, bindings, o.SourcesChosen, cmp.Or(o.ReviewSince, o.Since.UTC().String()), p.window, o.RetryFailed, o.ReviewDiscovery, o.PlanFirst)
	if _, err := o.store.db.ExecContext(ctx, "PRAGMA temp_store=FILE"); err != nil {
		return err
	}
	return o.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, stageSchema); err != nil {
			return err
		}
		var cutoff string
		err := tx.QueryRowContext(ctx, `SELECT request,cutoff FROM upload_v2_runs r WHERE intent=?1 AND (closed=0 OR EXISTS(
   SELECT 1 FROM upload_v2_owners o WHERE o.request=?2 AND o.run=r.run))
   ORDER BY EXISTS(SELECT 1 FROM upload_v2_owners o WHERE o.request=?2 AND o.run=r.run) DESC,rowid LIMIT 1`, p.intent, o.ReviewRequest).Scan(&p.request, &cutoff)
		if errors.Is(err, sql.ErrNoRows) {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			p.request = id.String()
			cutoff = o.Since.UTC().Format(time.RFC3339Nano)
		} else if err != nil {
			return err
		}
		o.Since, err = time.Parse(time.RFC3339Nano, cutoff)
		if err != nil {
			return err
		}
		for _, t := range o.State.Projects {
			eid := t.EnrollmentID
			ri := p.routes[eid]
			ri.cutoff = o.Since
			for source := range ri.runs {
				if err := parkObsolete(ctx, tx, eid, source, ri.authority); err != nil {
					return err
				}
				id, err := uuid.NewV7()
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO upload_v2_runs(run,request,intent,enrollment,project,authority,source,generation,cutoff,sequence,total,excluded,remaining,fixed)
 VALUES(?,?,?,?,?,?,?,?,?,0,0,0,0,?) ON CONFLICT(request,enrollment,source) DO NOTHING`, id.String(), p.request, p.intent, eid, t.ProjectID, ri.authority, source, reviewHash(o.ReviewGeneration), cutoff, o.PlanFirst); err != nil {
					return err
				}
				var run, authority, intent string
				var closed bool
				if err := tx.QueryRowContext(ctx, "SELECT run,closed,authority,intent FROM upload_v2_runs WHERE request=? AND enrollment=? AND source=?", p.request, eid, source).Scan(&run, &closed, &authority, &intent); err != nil {
					return err
				}
				if authority != ri.authority || intent != p.intent {
					return errInventory
				}
				if closed {
					delete(ri.runs, source)
					continue
				}
				ri.runs[source] = run
				if o.ReviewRequest != "" {
					if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO upload_v2_owners VALUES(?,?)", o.ReviewRequest, run); err != nil {
						return err
					}
				}
			}
			if len(ri.runs) > 0 {
				b := &routeBucket{project: t, label: planner.labelFor(t), sessions: map[string]*routeSessionPlan{}}
				planner.buckets[eid] = b
				p.works[eid] = &routeWork{b: b, st: p.states[eid], skipped: map[string]int{}}
			}
		}
		return nil
	})
}

func reviewUpload(ctx context.Context, planner *routePlanner, window time.Duration, report func(ProgressEvent), planTotal *int) (result error) {
	opts, sum := planner.opts, planner.sum
	p := &inventory{opts: opts, states: planner.existingStates, sum: sum, window: window, report: report, files: map[string]*familyIndex{}, sources: map[string]agents.HistorySource{}, works: map[string]*routeWork{}, blocked: map[string]string{}, incomplete: map[string]bool{}, routes: map[string]*projectInventory{}, parents: map[string]parentRoutes{}}
	if err := p.start(ctx, planner); err != nil {
		return err
	}
	finish := p.beginNotices(ctx)
	defer func() {
		if err := finish(result == nil); result == nil {
			result = err
		}
	}()
	if len(p.works) == 0 {
		return nil
	}
	sources, err := discoverSources(ctx, p.opts, opts.Now(), window, sum)
	if err != nil {
		return err
	}
	planner.cache = newScanCache(p.opts, opts.Now())
	complete := false
	defer func() { planner.cache.finish(complete) }()
	regular, recovery := deferWorktreeRecovery(ctx, p.opts, sources, func(ds discoveredSource) []agents.HistoryFile { return ds.files })
	for _, ds := range append(regular, recovery...) {
		p.incomplete[ds.src.SourceSystem()] = false
		if err := p.stage(ctx, ds, planner); err != nil {
			return err
		}
	}
	complete = true
	report(ProgressEvent{Kind: ProgressDiscover, Total: sum.DiscoveredFiles, Skips: maps.Clone(sum.SkippedSessions)})
	emitDiscoveryBlocked(planner.held, report)
	ids := slices.Sorted(maps.Keys(p.works))
	var waits projectWaits
	if opts.Supervised && len(ids) > 1 {
		ctx = context.WithValue(ctx, projectWaitKey{}, &waits)
	}
	plan := UploadPlan{HoldingsChecked: true, Projects: []PlanProject{}, SkippedSessions: map[string]int{}}
	for _, eid := range ids {
		w := p.works[eid]
		ri := p.routes[eid]
		if len(ri.runs) == 0 {
			continue
		}
		if reason, blocked := p.blocked[w.b.project.OrganizationID]; blocked {
			stopRouteWithIssue(w.b, 0, SkipOrgAccessLost, reason, BlockPhasePlan, report, sum)
			continue
		}
		if err := p.stageFrontier(ctx, eid); err != nil {
			return err
		}
		if !opts.PlanFirst && (len(w.st.InProgress) > 0 || opts.RetryFailed && len(w.st.Failed) > 0) {
			if err := p.flushReady(ctx, w, false); err != nil {
				return err
			}
			if w.b.carry != nil {
				continue
			}
		}
		if err := p.holdings(ctx, w); err != nil {
			return err
		}
		if w.b.carry != nil {
			continue
		}
		if err := p.flushReady(ctx, w, true); err != nil {
			return err
		}
		if opts.PlanFirst {
			if err := p.addPlan(ctx, w, &plan); err != nil {
				return err
			}
		} else if err := p.completePass(ctx, w); err != nil {
			return err
		}
	}
	if opts.PlanFirst {
		*planTotal = plan.Sessions
		report(ProgressEvent{Kind: ProgressPlan, Plan: &plan})
		for _, eid := range ids {
			w := p.works[eid]
			if w.b.carry != nil || len(p.routes[eid].runs) == 0 {
				continue
			}
			if _, blocked := p.blocked[w.b.project.OrganizationID]; blocked {
				continue
			}
			if err := p.send(ctx, w); err != nil {
				return err
			}
			if w.b.carry == nil {
				if err := p.completePass(ctx, w); err != nil {
					return err
				}
			}
		}
	}
	if opts.Supervised {
		pending, err := opts.pendingReview(ctx)
		if err != nil {
			return err
		}
		sum.PendingReview = pending
		if err := waits.finish(ctx, opts.Transport); err != nil {
			return err
		}
	}
	appendAgedOutFailures(opts.State.Projects, opts.chosenSources(), p.states, planner.labelFor, sum)
	slices.SortStableFunc(sum.ProjectIssues, func(a, b ProjectIssue) int { return strings.Compare(a.EnrollmentID, b.EnrollmentID) })
	return nil
}

func (w *projectWaits) finish(ctx context.Context, t *Transport) error {
	if delay := time.Until(w.until); delay > 0 {
		return t.Keepalive.sleep(ctx, delay, w.phase, w.status, t.sleep)
	}
	return nil
}
