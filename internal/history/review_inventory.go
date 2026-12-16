package history

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type reviewConsent struct {
	Generation int64
	Required   []string
}

type projectInventory struct {
	authority, sources string
	total, offset      int
	cutoff             time.Time
	resumeOnly         bool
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
	t.Policy.FetchedAt = time.Time{}
	return reviewHash(st.StateID, st.Account, st.Profile, t.EnrollmentID, t.OrganizationID, t.ProjectID, t.AuthURL, t.Personal, t.Policy, user, endpoint)
}

func (p *inventory) binding(t routing.Project) *projectInventory {
	ri := &projectInventory{cutoff: p.opts.Since}
	if p.opts.blockedLegacy[t.EnrollmentID] != nil {
		return ri
	}
	var names []string
	for _, src := range p.opts.Sources {
		if sourceConsented(src, p.opts, t.Policy.Global()) {
			names = append(names, src.SourceSystem())
		}
	}
	if len(names) == 0 || p.opts.ReviewAllowed != nil && !p.opts.ReviewAllowed() {
		return ri
	}
	slices.Sort(names)
	b, _ := json.Marshal(reviewConsent{Generation: p.opts.State.ConsentGeneration, Required: names})
	ri.sources = string(b)
	ri.authority = p.opts.authority(p.opts.State, t)
	return ri
}

func (p *inventory) start(ctx context.Context, planner *routePlanner) error {
	opts := &p.opts
	names := make([]string, 0, len(opts.Sources))
	for _, src := range opts.Sources {
		names = append(names, src.SourceSystem())
	}
	slices.Sort(names)
	p.intent = reviewHash(opts.Account, opts.Profile, opts.AuthURL, names, opts.SourcesChosen, cmp.Or(opts.ReviewSince, opts.Since.UTC().String()), p.window, opts.RetryFailed, opts.ReviewDiscovery)
	p.request = opts.ReviewRequest
	if p.request == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		p.request = id.String()
	}
	original := opts.Since
	if err := opts.store.initReview(); err != nil {
		return err
	}
	return opts.store.write(false, func(_ context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, stageSchema); err != nil {
			return err
		}
		for _, t := range opts.State.Projects {
			eid := t.EnrollmentID
			ri := p.binding(t)
			ri.cutoff = original
			p.routes[eid] = ri
			if ri.authority == "" {
				continue
			}
			var cutoff string
			err := tx.QueryRowContext(ctx, "SELECT cutoff FROM review_runs WHERE intent=? AND closed=0 AND enrollment=? AND authority=? ORDER BY rowid LIMIT 1", p.intent, eid, ri.authority).Scan(&cutoff)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			frozen, err := time.Parse(time.RFC3339Nano, cutoff)
			if err != nil {
				return err
			}
			ri.cutoff = frozen
			if frozen.Before(opts.Since) {
				opts.Since = frozen
			}
			p.resumed[eid] = true
			b := &routeBucket{project: t, label: planner.labelFor(t), sessions: map[string]*routeSessionPlan{}}
			p.works[eid] = &routeWork{b: b, st: p.states[eid], skipped: map[string]int{}}
			planner.buckets[eid] = b
		}
		return nil
	})
}

func reviewUpload(ctx context.Context, planner *routePlanner, window time.Duration, report func(ProgressEvent), planTotal *int) (result error) {
	opts, sum := planner.opts, planner.sum
	p := &inventory{opts: opts, states: planner.existingStates, sum: sum, window: window, report: report, files: map[string]*familyIndex{}, sources: map[string]agents.HistorySource{}, works: map[string]*routeWork{}, blocked: map[string]string{}, resumed: map[string]bool{}, routes: map[string]*projectInventory{}}
	if err := p.start(ctx, planner); err != nil {
		return err
	}
	finish := p.opts.beginNotices(ctx)
	defer func() {
		if err := finish(result == nil); result == nil {
			result = err
		}
	}()
	stopWatching := p.watchSources(ctx)
	defer stopWatching()
	sources, err := discoverSources(ctx, p.opts, opts.Now(), window, sum)
	if err != nil {
		return err
	}
	planner.cache = newScanCache(opts, opts.Now())
	complete := false
	defer func() { planner.cache.finish(complete) }()
	regular, recovery := deferWorktreeRecovery(ctx, p.opts, sources, func(ds discoveredSource) []agents.HistoryFile { return ds.files })
	p.parents = make(map[string]parentRoutes)
	for _, ds := range append(regular, recovery...) {
		if err := p.stage(ctx, ds, planner); err != nil {
			return err
		}
	}
	complete = true
	report(ProgressEvent{Kind: ProgressDiscover, Total: sum.DiscoveredFiles, Skips: maps.Clone(sum.SkippedSessions)})
	emitDiscoveryBlocked(planner.held, report)
	if len(p.works) == 0 && sum.DiscoveredFiles == 0 && sum.UnreadableRoots == 0 {
		var selected []routing.Project
		for _, project := range opts.State.Projects {
			if p.routes[project.EnrollmentID].authority == "" {
				continue
			}
			state, cur, _, _, ok, err := recheckRouteProject(opts, project.EnrollmentID, opts.Now())
			if err != nil {
				return err
			}
			if ok && opts.authority(state, cur) == p.routes[project.EnrollmentID].authority {
				selected = append(selected, cur)
			}
		}
		if len(selected) == 1 {
			t := selected[0]
			p.works[t.EnrollmentID] = &routeWork{b: &routeBucket{project: t, label: planner.labelFor(t), sessions: map[string]*routeSessionPlan{}}, st: p.states[t.EnrollmentID], skipped: map[string]int{}}
		}
	}
	ids := slices.Sorted(maps.Keys(p.works))
	var waits projectWaits
	if opts.Supervised && len(ids) > 1 {
		ctx = context.WithValue(ctx, projectWaitKey{}, &waits)
	}
	plan := UploadPlan{HoldingsChecked: true, Projects: []PlanProject{}, SkippedSessions: map[string]int{}}
	for _, eid := range ids {
		w := p.works[eid]
		t := w.b.project
		if _, blocked := p.blocked[t.OrganizationID]; !blocked {
			if err := p.holdings(ctx, w); err != nil {
				return err
			}
		}
		if reason, blocked := p.blocked[t.OrganizationID]; blocked && w.b.carry == nil {
			stopRouteWithIssue(w.b, 0, SkipOrgAccessLost, reason, BlockPhasePlan, report, sum)
		}
		if w.b.carry != nil && !p.routes[eid].resumeOnly {
			continue
		}
		fresh, cur, skip, reason, ok, err := recheckRouteProject(opts, eid, opts.Now())
		if err != nil {
			return err
		}
		if !ok {
			stopRouteWithIssue(w.b, 0, skip, reason, BlockPhasePlan, report, sum)
			continue
		}
		ri := p.routes[eid]
		if opts.authority(fresh, cur) != ri.authority || opts.ReviewAllowed != nil && !opts.ReviewAllowed() {
			ri.authority = ""
		}
		for _, other := range ids {
			if other != eid && p.works[other].b.project.ProjectID == t.ProjectID {
				ri.authority = ""
			}
		}
		if ri.authority != "" {
			if err := p.summarize(ctx, w); err != nil {
				return err
			}
			fresh, cur, _, _, ok, err := recheckRouteProject(opts, eid, opts.Now())
			if err != nil {
				return err
			}
			if !ok || opts.authority(fresh, cur) != ri.authority || opts.ReviewAllowed != nil && !opts.ReviewAllowed() {
				ri.authority = ""
			}
		}
		if err := p.freeze(ctx, w, &plan); err != nil {
			return err
		}
		p.opts.pump.signal()
	}
	*planTotal = plan.Sessions
	report(ProgressEvent{Kind: ProgressPlan, Plan: &plan})
	for _, eid := range ids {
		w := p.works[eid]
		if w.b.carry != nil && !p.routes[eid].resumeOnly {
			continue
		}
		if reason, blocked := p.blocked[w.b.project.OrganizationID]; blocked {
			stopRouteWithIssue(w.b, p.routes[eid].total, SkipOrgAccessLost, reason, BlockPhaseUpload, report, sum)
			continue
		}
		if err := p.send(ctx, w); err != nil {
			return err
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
