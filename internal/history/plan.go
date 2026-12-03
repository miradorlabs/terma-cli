package history

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type routeWork struct {
	b          *routeBucket
	st         RouteState
	resume     []*routeSessionPlan
	upload     []*routeSessionPlan
	prevFailed []FailedSession
	skipped    map[string]int
	key        string
	held       HeldSet
}

func prepareRouteWork(
	opts Options,
	existingStates map[string]RouteState,
	b *routeBucket,
	sum *Summary,
) (*routeWork, []*routeSessionPlan, error) {
	eid := b.project.EnrollmentID
	st, ok := existingStates[eid]
	if !ok {
		var err error
		st, _, err = LoadState(opts.StateDir, opts.Account, opts.Profile, eid, b.project.ProjectID)
		if err != nil {
			return nil, nil, err
		}
	}
	w := &routeWork{b: b, st: st, skipped: map[string]int{}}
	skipped := func(reason string) {
		sum.addSkippedSession(reason, 1)
		w.skipped[reason]++
	}

	var candidateQueue []*routeSessionPlan
	for _, sp := range sortedPlans(b.sessions) {
		if st.IsDone(sp.key) {
			skipped(SkipAlreadyDone)
			continue
		}
		if frec, failed := st.IsFailed(sp.key); failed && opts.RetryFailed {
			w.resume = append(w.resume, sp)
			continue
		} else if failed {
			skipped(SkipFailedPreviously)
			w.prevFailed = append(w.prevFailed, FailedSession{
				EnrollmentID:    eid,
				ProjectID:       b.project.ProjectID,
				ProjectLabel:    b.label,
				SourceSystem:    frec.SourceSystem,
				SessionID:       frec.SessionID,
				Reason:          frec.Reason,
				RejectedRecords: frec.RejectedRecords,
				Previously:      true,
				FailedAt:        frec.FailedAt,
			})
			continue
		}
		if st.IsInProgress(sp.key) {
			w.resume = append(w.resume, sp)
		} else {
			candidateQueue = append(candidateQueue, sp)
		}
	}

	rp := RoutePlan{
		EnrollmentID:   eid,
		ProjectID:      b.project.ProjectID,
		ProjectLabel:   b.label,
		Sessions:       len(w.resume) + len(candidateQueue),
		ResumeSessions: len(w.resume),
	}
	for _, sp := range w.resume {
		rp.Records += sp.records
		rp.EstimatedBytes += sp.estimatedBytes
	}
	for _, sp := range candidateQueue {
		rp.Records += sp.records
		rp.EstimatedBytes += sp.estimatedBytes
	}
	if rp.Sessions > 0 {
		sum.Planned = append(sum.Planned, rp)
	}
	return w, candidateQueue, nil
}

func planRoute(
	ctx context.Context,
	opts Options,
	existingStates map[string]RouteState,
	b *routeBucket,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
) (*routeWork, error) {
	w, candidateQueue, err := prepareRouteWork(opts, existingStates, b, sum)
	if err != nil {
		return nil, err
	}
	sum.Failed = append(sum.Failed, w.prevFailed...)
	if opts.DryRun || len(w.resume)+len(candidateQueue) == 0 {
		w.upload = candidateQueue
		return w, nil
	}
	if reason, blocked := orgBlocked[b.project.OrganizationID]; blocked {
		stopRouteWithIssue(b, len(w.resume)+len(candidateQueue), SkipOrgAccessLost, reason, BlockPhasePlan, report, sum)
		w.resume = nil
		return w, nil
	}
	key, keyOK := resolveRouteServerKey(opts, b, len(w.resume)+len(candidateQueue), BlockPhasePlan, report, sum)
	if !keyOK {
		w.resume = nil
		return w, nil
	}
	w.key = key
	if len(candidateQueue) == 0 {
		return w, nil
	}
	freshState, _, checkSkip, checkReason, routeOK, fatalErr := recheckRouteProject(opts, b.project.EnrollmentID, nowFn())
	if fatalErr != nil {
		return nil, fatalErr
	}
	if !routeOK {
		stopRouteWithIssue(b, len(w.resume)+len(candidateQueue), checkSkip, checkReason, BlockPhasePlan, report, sum)
		w.resume = nil
		return w, nil
	}
	upload, held, heldSet, orgBlockedRoute, err := filterHeldCandidates(ctx, opts, freshState, b, &w.st, candidateQueue, w.resume, nowFn, report, orgBlocked, sum)
	if err != nil {
		return nil, err
	}
	w.held = heldSet
	if held > 0 {
		w.skipped[SkipAlreadyHeld] += held
	}
	if orgBlockedRoute {
		w.resume = nil
	}
	w.upload = upload
	return w, nil
}

func runRouteLegacy(
	ctx context.Context,
	opts Options,
	existingStates map[string]RouteState,
	b *routeBucket,
	activeWindow time.Duration,
	maxReqBytes int,
	userIDFor func(routing.Project, string) string,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
) error {
	w, candidateQueue, err := prepareRouteWork(opts, existingStates, b, sum)
	if err != nil {
		return err
	}
	sum.Failed = append(sum.Failed, w.prevFailed...)
	if opts.DryRun || len(w.resume)+len(candidateQueue) == 0 {
		return nil
	}
	if reason, blocked := orgBlocked[b.project.OrganizationID]; blocked {
		totalSkip := len(w.resume) + len(candidateQueue)
		sum.addSkippedSession(SkipOrgAccessLost, totalSkip)
		sum.ProjectIssues = append(sum.ProjectIssues, ProjectIssue{
			EnrollmentID: b.project.EnrollmentID, ProjectID: b.project.ProjectID, ProjectLabel: b.label,
			Skipped: totalSkip, Reason: reason,
		})
		return nil
	}

	pacer := opts.Transport.NewRoutePacer()
	endpoint := ""
	if opts.EndpointFor != nil {
		endpoint = opts.EndpointFor(b.project.ProjectID)
	}
	serverKey, keyOK := resolveRouteServerKey(opts, b, len(w.resume)+len(candidateQueue), BlockPhaseUpload, report, sum)
	if !keyOK {
		return nil
	}
	stopped, err := uploadSessionQueue(ctx, opts, &w.st, b, w.resume, pacer, endpoint, serverKey, activeWindow, maxReqBytes, len(candidateQueue), userIDFor, nowFn, report, orgBlocked, sum, HeldSet{})
	if err != nil || stopped {
		return err
	}
	if len(candidateQueue) == 0 {
		return nil
	}
	freshState, _, checkSkip, checkReason, routeOK, fatalErr := recheckRouteProject(opts, b.project.EnrollmentID, nowFn())
	if fatalErr != nil {
		return fatalErr
	}
	if !routeOK {
		stopRouteWithIssue(b, len(candidateQueue), checkSkip, checkReason, BlockPhaseUpload, report, sum)
		return nil
	}
	uploadQueue, _, heldSet, _, err := filterHeldCandidates(ctx, opts, freshState, b, &w.st, candidateQueue, nil, nowFn, report, orgBlocked, sum)
	if err != nil {
		return err
	}
	_, err = uploadSessionQueue(ctx, opts, &w.st, b, uploadQueue, pacer, endpoint, serverKey, activeWindow, maxReqBytes, 0, userIDFor, nowFn, report, orgBlocked, sum, heldSet)
	return err
}

func applyOrgBlocksToPlanned(works []*routeWork, orgBlocked map[string]string, report func(ProgressEvent), sum *Summary) {
	if len(orgBlocked) == 0 {
		return
	}
	for _, w := range works {
		total := len(w.resume) + len(w.upload)
		if total == 0 {
			continue
		}
		reason, blocked := orgBlocked[w.b.project.OrganizationID]
		if !blocked {
			continue
		}
		stopRouteWithIssue(w.b, total, SkipOrgAccessLost, reason, BlockPhasePlan, report, sum)
		w.resume = nil
		w.upload = nil
	}
}

func buildUploadPlan(works []*routeWork, holdingsChecked bool) UploadPlan {
	plan := UploadPlan{HoldingsChecked: holdingsChecked, Projects: []PlanProject{}, SkippedSessions: map[string]int{}}
	seenSource := map[string]bool{}
	for _, w := range works {
		project := PlanProject{EnrollmentID: w.b.project.EnrollmentID, ProjectID: w.b.project.ProjectID, ProjectLabel: w.b.label, ResumeSessions: len(w.resume), SkippedSessions: map[string]int{}}
		w.resume, w.upload = deferChildrenOfUploads(w.resume, w.upload)
		for reason, n := range w.skipped {
			if n > 0 {
				project.SkippedSessions[reason] += n
				plan.SkippedSessions[reason] += n
			}
		}
		for _, sp := range slices.Concat(w.resume, w.upload) {
			if _, dbBacked := sp.source.(agents.HistorySessionStatter); !dbBacked {
				if snap, reason := statHistoryFile(sp.file); reason == "" {
					sp.sourceBytes = snap.size
				}
			}
			plan.Sessions++
			sp.overall = plan.Sessions
			project.Sessions++
			project.Records += sp.records
			project.SourceBytes += sp.sourceBytes
			project.EstimatedBytes += sp.estimatedBytes
			if !seenSource[sp.key] {
				seenSource[sp.key] = true
				plan.SourceBytes += sp.sourceBytes
			}
		}
		if project.Sessions == 0 && len(project.SkippedSessions) == 0 {
			continue
		}
		plan.ResumeSessions += project.ResumeSessions
		plan.Records += project.Records
		plan.EstimatedBytes += project.EstimatedBytes
		plan.Projects = append(plan.Projects, project)
	}
	return plan
}

func uploadRoute(
	ctx context.Context,
	opts Options,
	w *routeWork,
	activeWindow time.Duration,
	maxReqBytes int,
	userIDFor func(routing.Project, string) string,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
) error {
	b := w.b
	total := len(w.resume) + len(w.upload)
	if total == 0 {
		return nil
	}
	if reason, blocked := orgBlocked[b.project.OrganizationID]; blocked {
		stopRouteWithIssue(b, total, SkipOrgAccessLost, reason, BlockPhaseUpload, report, sum)
		return nil
	}

	pacer := opts.Transport.NewRoutePacer()
	endpoint := ""
	if opts.EndpointFor != nil {
		endpoint = opts.EndpointFor(b.project.ProjectID)
	}
	stopped, err := uploadSessionQueue(ctx, opts, &w.st, b, w.resume, pacer, endpoint, w.key, activeWindow, maxReqBytes, len(w.upload), userIDFor, nowFn, report, orgBlocked, sum, w.held)
	if err != nil || stopped {
		return err
	}
	_, err = uploadSessionQueue(ctx, opts, &w.st, b, w.upload, pacer, endpoint, w.key, activeWindow, maxReqBytes, 0, userIDFor, nowFn, report, orgBlocked, sum, w.held)
	return err
}

func uploadSessionQueue(
	ctx context.Context,
	opts Options,
	st *RouteState,
	b *routeBucket,
	queue []*routeSessionPlan,
	pacer *RoutePacer,
	endpoint, serverKey string,
	activeWindow time.Duration,
	maxReqBytes, extraRemaining int,
	userIDFor func(routing.Project, string) string,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
	held HeldSet,
) (bool, error) {
	for i, sp := range queue {
		stopRoute, retErr := uploadOneSession(ctx, opts, st, b, sp, pacer, endpoint, serverKey, activeWindow, maxReqBytes, i+1, len(queue), extraRemaining, userIDFor, nowFn, report, sum, orgBlocked, held)
		if retErr != nil {
			return true, retErr
		}
		if stopRoute {
			return true, nil
		}
	}
	return false, nil
}

type heldRoute struct {
	project    routing.Project
	label      string
	skipReason string
	sessions   map[string]bool
}

func emitDiscoveryBlocked(held map[string]*heldRoute, report func(ProgressEvent)) {
	if len(held) == 0 {
		return
	}
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, eid := range ids {
		hr := held[eid]
		state := strings.TrimPrefix(hr.skipReason, SkipProjectBlockedPrefix)
		report(ProgressEvent{
			Kind:         ProgressRouteBlocked,
			RouteLabel:   hr.label,
			EnrollmentID: hr.project.EnrollmentID,
			ProjectID:    hr.project.ProjectID,
			SkipReason:   hr.skipReason,
			Phase:        BlockPhaseDiscovery,
			Reason:       "project is currently blocked (" + state + ")",
			Skipped:      len(hr.sessions),
		})
	}
}
