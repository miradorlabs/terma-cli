package history

import (
	"context"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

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
	plannedBefore := len(sum.Planned)
	w, candidateQueue, err := prepareRouteWork(opts, existingStates, b, sum)
	if err != nil {
		return err
	}
	mergePlannedTail(sum, plannedBefore)
	defer func() { existingStates[b.project.EnrollmentID] = w.st }()
	sum.Failed = append(sum.Failed, w.prevFailed...)
	if opts.DryRun || len(w.resume)+len(candidateQueue) == 0 {
		return nil
	}
	if c := b.carry; c != nil && c.stopped {
		n := len(w.resume) + len(candidateQueue)
		sum.addSkippedSession(c.stopSkipReason, n)
		sum.ProjectIssues[c.stopIssueIdx].Skipped += n
		return nil
	}
	if reason, blocked := orgBlocked[b.project.OrganizationID]; blocked {
		totalSkip := len(w.resume) + len(candidateQueue)
		sum.addSkippedSession(SkipOrgAccessLost, totalSkip)
		sum.ProjectIssues = append(sum.ProjectIssues, ProjectIssue{
			EnrollmentID: b.project.EnrollmentID, ProjectID: b.project.ProjectID, ProjectLabel: b.label,
			Skipped: totalSkip, Reason: reason,
		})
		b.markStopped(SkipOrgAccessLost, len(sum.ProjectIssues)-1)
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
	independent, deferred := splitDeferredResume(b, w.resume, candidateQueue)
	stopped, err := uploadSessionQueue(ctx, opts, &w.st, b, independent, pacer, endpoint, serverKey, activeWindow, maxReqBytes, len(candidateQueue)+len(deferred), userIDFor, nowFn, report, orgBlocked, sum, HeldSet{})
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
		stopRouteWithIssue(b, len(candidateQueue)+len(deferred), checkSkip, checkReason, BlockPhaseUpload, report, sum)
		return nil
	}
	uploadQueue, _, heldSet, _, holdStopped, err := filterHeldCandidates(ctx, opts, freshState, b, &w.st, candidateQueue, deferred, true, nowFn, report, orgBlocked, sum)
	if err != nil || holdStopped {
		return err
	}
	queue := uploadQueue
	if len(deferred) > 0 {
		queue = orderParentsFirst(slices.Concat(uploadQueue, deferred))
	}
	_, err = uploadSessionQueue(ctx, opts, &w.st, b, queue, pacer, endpoint, serverKey, activeWindow, maxReqBytes, 0, userIDFor, nowFn, report, orgBlocked, sum, heldSet)
	return err
}

func splitDeferredResume(b *routeBucket, resume, candidates []*routeSessionPlan) (independent, deferred []*routeSessionPlan) {
	if len(resume) == 0 || len(candidates) == 0 {
		return resume, nil
	}
	waiting := make(map[string]bool, len(candidates))
	for _, sp := range candidates {
		waiting[sp.key] = true
	}
	resuming := make(map[string]*routeSessionPlan, len(resume))
	for _, sp := range resume {
		resuming[sp.key] = sp
	}
	memo := map[string]bool{}
	var waits func(sp *routeSessionPlan, seen map[string]bool) bool
	waits = func(sp *routeSessionPlan, seen map[string]bool) bool {
		if v, ok := memo[sp.key]; ok {
			return v
		}
		result := false
		for k := parentKey(sp); k != "" && !seen[k]; {
			seen[k] = true
			if waiting[k] {
				result = true
				break
			}
			if p := resuming[k]; p != nil {
				result = waits(p, seen)
				break
			}
			p := b.sessions[k]
			if p == nil {
				break
			}
			k = parentKey(p)
		}
		memo[sp.key] = result
		return result
	}
	for _, sp := range resume {
		if waits(sp, map[string]bool{sp.key: true}) {
			deferred = append(deferred, sp)
		} else {
			independent = append(independent, sp)
		}
	}
	return independent, deferred
}

func mergePlannedTail(sum *Summary, before int) {
	if len(sum.Planned) <= before {
		return
	}
	added := sum.Planned[before:]
	kept := sum.Planned[:before]
	for _, rp := range added {
		i := slices.IndexFunc(kept, func(p RoutePlan) bool { return p.EnrollmentID == rp.EnrollmentID })
		if i < 0 {
			kept = append(kept, rp)
			continue
		}
		kept[i].Sessions += rp.Sessions
		kept[i].ResumeSessions += rp.ResumeSessions
		kept[i].Records += rp.Records
		kept[i].EstimatedBytes += rp.EstimatedBytes
	}
	sum.Planned = kept
}
