package history

import (
	"context"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

// routeWork is one team's share of the plan: the sessions it resumes, sent first and
// without a holdings check, and those left after the holdings check.
type routeWork struct {
	b          *routeBucket
	st         RouteState
	resume     []*routeSessionPlan
	upload     []*routeSessionPlan
	prevFailed []FailedSession // stored permanent failures, appended in route order
	skipped    map[string]int  // sessions planning left out, by skip reason
	key        string          // the team's server key, on a server-key profile
}

// prepareRouteWork loads one team's state, partitions its sessions into done/failed/resume/
// new candidates, and records its RoutePlan on sum.Planned.
func prepareRouteWork(
	opts Options,
	existingStates map[string]RouteState,
	b *routeBucket,
	sum *Summary,
) (*routeWork, []*routeSessionPlan, error) {
	eid := b.team.EnrollmentID
	st, ok := existingStates[eid]
	if !ok {
		var err error
		st, _, err = LoadState(opts.StateDir, opts.Account, opts.Profile, eid, b.team.TeamID)
		if err != nil {
			return nil, nil, err
		}
	}
	w := &routeWork{b: b, st: st, skipped: map[string]int{}}
	// Sessions left out while planning are counted on the plan, not reported one by one: a
	// machine that uploaded thousands before would otherwise repeat them on every run.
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
			w.resume = append(w.resume, sp) // no holdings check: part may be held already
			continue
		} else if failed {
			skipped(SkipFailedPreviously)
			w.prevFailed = append(w.prevFailed, FailedSession{
				EnrollmentID:    eid,
				TeamID:          b.team.TeamID,
				TeamLabel:       b.label,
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
		TeamID:         b.team.TeamID,
		TeamLabel:      b.label,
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

// planRoute prepares one team's work for plan-first (--json-stream) uploads: outside a dry
// run it checks org blocks, server key, live route state, and server holdings before any
// session is uploaded. A failed holdings check stops only new candidates; resumed sessions
// remain in the plan and still upload.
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
	// An organization that refused access for an earlier team refuses this one too: it
	// stops whole, and its server is not asked.
	if reason, blocked := orgBlocked[b.team.OrganizationID]; blocked {
		stopRouteWithIssue(b, len(w.resume)+len(candidateQueue), SkipOrgAccessLost, reason, BlockPhasePlan, report, sum)
		w.resume = nil
		return w, nil
	}
	// A server-key profile without this team's key can neither ask nor send: the team
	// stops whole, before its server is asked.
	key, keyOK := resolveRouteServerKey(opts, b, len(w.resume)+len(candidateQueue), BlockPhasePlan, report, sum)
	if !keyOK {
		w.resume = nil
		return w, nil
	}
	w.key = key
	if len(candidateQueue) == 0 {
		return w, nil
	}
	// A team that cannot be sent to now stops whole, its resumed sessions with it, as the
	// first resumed session's own recheck would stop it.
	freshState, _, checkSkip, checkReason, routeOK, fatalErr := recheckRouteTeam(opts, b.team.EnrollmentID, nowFn())
	if fatalErr != nil {
		return nil, fatalErr
	}
	if !routeOK {
		stopRouteWithIssue(b, len(w.resume)+len(candidateQueue), checkSkip, checkReason, BlockPhasePlan, report, sum)
		w.resume = nil
		return w, nil
	}
	upload, held, orgBlockedRoute, err := filterHeldCandidates(ctx, opts, freshState, b, candidateQueue, len(w.resume), nowFn, report, orgBlocked, sum)
	if err != nil {
		return nil, err
	}
	if held > 0 {
		w.skipped[SkipAlreadyHeld] += held
	}
	if orgBlockedRoute {
		w.resume = nil // org refused access: resumed sessions counted in the org issue
	}
	w.upload = upload
	return w, nil
}

// runRouteLegacy runs one team in main's order (for non-stream modes): prepare, upload
// resumed sessions first, then recheck, check server holdings for new candidates, and
// upload remaining candidates.
func runRouteLegacy(
	ctx context.Context,
	opts Options,
	existingStates map[string]RouteState,
	b *routeBucket,
	activeWindow time.Duration,
	maxReqBytes int,
	userIDFor func(routing.Team, string) string,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	reachCache map[string]familyVerdict,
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
	if reason, blocked := orgBlocked[b.team.OrganizationID]; blocked {
		totalSkip := len(w.resume) + len(candidateQueue)
		sum.addSkippedSession(SkipOrgAccessLost, totalSkip)
		sum.TeamIssues = append(sum.TeamIssues, TeamIssue{
			EnrollmentID: b.team.EnrollmentID, TeamID: b.team.TeamID, TeamLabel: b.label,
			Skipped: totalSkip, Reason: reason,
		})
		return nil
	}

	pacer := opts.Transport.NewRoutePacer()
	endpoint := ""
	if opts.EndpointFor != nil {
		endpoint = opts.EndpointFor(b.team.TeamID)
	}
	serverKey, keyOK := resolveRouteServerKey(opts, b, len(w.resume)+len(candidateQueue), BlockPhaseUpload, report, sum)
	if !keyOK {
		return nil
	}
	stopped, err := uploadSessionQueue(ctx, opts, &w.st, b, w.resume, pacer, endpoint, serverKey, activeWindow, maxReqBytes, len(candidateQueue), userIDFor, nowFn, report, orgBlocked, reachCache, sum)
	if err != nil || stopped {
		return err
	}
	if len(candidateQueue) == 0 {
		return nil
	}
	freshState, _, checkSkip, checkReason, routeOK, fatalErr := recheckRouteTeam(opts, b.team.EnrollmentID, nowFn())
	if fatalErr != nil {
		return fatalErr
	}
	if !routeOK {
		stopRouteWithIssue(b, len(candidateQueue), checkSkip, checkReason, BlockPhaseUpload, report, sum)
		return nil
	}
	uploadQueue, _, _, err := filterHeldCandidates(ctx, opts, freshState, b, candidateQueue, 0, nowFn, report, orgBlocked, sum)
	if err != nil {
		return err
	}
	_, err = uploadSessionQueue(ctx, opts, &w.st, b, uploadQueue, pacer, endpoint, serverKey, activeWindow, maxReqBytes, 0, userIDFor, nowFn, report, orgBlocked, reachCache, sum)
	return err
}

// applyOrgBlocksToPlanned blocks any earlier-planned team whose organization refused
// access during a later team's holdings check, so the emitted plan counts only work that
// will actually be attempted.
func applyOrgBlocksToPlanned(works []*routeWork, orgBlocked map[string]string, report func(ProgressEvent), sum *Summary) {
	if len(orgBlocked) == 0 {
		return
	}
	for _, w := range works {
		total := len(w.resume) + len(w.upload)
		if total == 0 {
			continue
		}
		reason, blocked := orgBlocked[w.b.team.OrganizationID]
		if !blocked {
			continue
		}
		stopRouteWithIssue(w.b, total, SkipOrgAccessLost, reason, BlockPhasePlan, report, sum)
		w.resume = nil
		w.upload = nil
	}
}

// buildUploadPlan totals what is left to send to every team, numbering the session-team
// uploads in the order they will be sent. SourceBytes is each transcript's own files on
// disk, counted at most once in the top-level plan even when a transcript splits across
// multiple teams.
func buildUploadPlan(works []*routeWork, holdingsChecked bool) UploadPlan {
	plan := UploadPlan{HoldingsChecked: holdingsChecked, Teams: []PlanTeam{}, SkippedSessions: map[string]int{}}
	seenSource := map[string]bool{}
	for _, w := range works {
		team := PlanTeam{EnrollmentID: w.b.team.EnrollmentID, TeamID: w.b.team.TeamID, TeamLabel: w.b.label, ResumeSessions: len(w.resume), SkippedSessions: map[string]int{}}
		for reason, n := range w.skipped {
			if n > 0 {
				team.SkippedSessions[reason] += n
				plan.SkippedSessions[reason] += n
			}
		}
		for _, sp := range slices.Concat(w.resume, w.upload) {
			// The session's own files: a subagent's transcript is a session of its own.
			if snap, reason := statHistoryFile(sp.file); reason == "" {
				sp.sourceBytes = snap.size
			}
			plan.Sessions++
			sp.overall = plan.Sessions
			team.Sessions++
			team.Records += sp.records
			team.SourceBytes += sp.sourceBytes
			team.EstimatedBytes += sp.estimatedBytes
			if !seenSource[sp.key] {
				seenSource[sp.key] = true
				plan.SourceBytes += sp.sourceBytes
			}
		}
		if team.Sessions == 0 && len(team.SkippedSessions) == 0 {
			continue
		}
		plan.ResumeSessions += team.ResumeSessions
		plan.Records += team.Records
		plan.EstimatedBytes += team.EstimatedBytes
		plan.Teams = append(plan.Teams, team)
	}
	return plan
}

// uploadRoute sends one team's planned sessions: the resumed ones first, then the new ones
// its server did not hold.
func uploadRoute(
	ctx context.Context,
	opts Options,
	w *routeWork,
	activeWindow time.Duration,
	maxReqBytes int,
	userIDFor func(routing.Team, string) string,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	reachCache map[string]familyVerdict,
	sum *Summary,
) error {
	b := w.b
	total := len(w.resume) + len(w.upload)
	if total == 0 {
		return nil
	}
	if reason, blocked := orgBlocked[b.team.OrganizationID]; blocked {
		stopRouteWithIssue(b, total, SkipOrgAccessLost, reason, BlockPhaseUpload, report, sum)
		return nil
	}

	pacer := opts.Transport.NewRoutePacer()
	endpoint := ""
	if opts.EndpointFor != nil {
		endpoint = opts.EndpointFor(b.team.TeamID)
	}
	stopped, err := uploadSessionQueue(ctx, opts, &w.st, b, w.resume, pacer, endpoint, w.key, activeWindow, maxReqBytes, len(w.upload), userIDFor, nowFn, report, orgBlocked, reachCache, sum)
	if err != nil || stopped {
		return err
	}
	_, err = uploadSessionQueue(ctx, opts, &w.st, b, w.upload, pacer, endpoint, w.key, activeWindow, maxReqBytes, 0, userIDFor, nowFn, report, orgBlocked, reachCache, sum)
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
	userIDFor func(routing.Team, string) string,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	reachCache map[string]familyVerdict,
	sum *Summary,
) (bool, error) {
	for i, sp := range queue {
		stopRoute, retErr := uploadOneSession(ctx, opts, st, b, sp, pacer, endpoint, serverKey, activeWindow, maxReqBytes, i+1, len(queue), extraRemaining, userIDFor, nowFn, report, sum, orgBlocked, reachCache)
		if retErr != nil {
			return true, retErr
		}
		if stopRoute {
			return true, nil
		}
	}
	return false, nil
}
