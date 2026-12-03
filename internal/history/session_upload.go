package history

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const maxConsecutiveRejections = 5

type preAttemptStopError struct {
	skipReason string
	reason     string
	active     bool
}

func (e *preAttemptStopError) Error() string { return e.reason }

func uploadOneSession(
	ctx context.Context,
	opts Options,
	st *RouteState,
	b *routeBucket,
	sp *routeSessionPlan,
	pacer *RoutePacer,
	endpoint, serverKey string,
	activeWindow time.Duration,
	maxReqBytes, idx, total, extraRemaining int,
	userIDFor func(routing.Project, string) string,
	nowFn func() time.Time,
	report func(ProgressEvent),
	sum *Summary,
	orgBlocked map[string]string,
	held HeldSet,
) (stopRoute bool, fatalErr error) {
	if err := ctx.Err(); err != nil {
		sum.Interrupted = true
		return true, err
	}
	remaining := max(1, total-idx+1) + max(0, extraRemaining)
	skipped := func(reason string) {
		sum.addSkippedSession(reason, 1)
		report(sessionEvent(ProgressSessionSkipped, b, sp, reason))
	}

	preSnap, statSkip, statErr := statSession(ctx, sp.source, sp.file, sp.companions)
	if statErr != nil {
		sum.Interrupted = true
		return true, statErr
	}
	if statSkip != "" {
		skipped(statSkip)
		return false, nil
	}
	now := nowFn()
	if snapshotActive(now, preSnap, activeWindow) {
		skipped(SkipActive)
		return false, nil
	}

	freshState, freshProject, skipReason, reasonDetail, ok, fatalErr := recheckRouteProject(opts, b.project.EnrollmentID, now)
	if fatalErr != nil {
		return true, fatalErr
	}
	if !ok {
		return stopRouteWithIssue(b, remaining, skipReason, reasonDetail, BlockPhaseUpload, report, sum), nil
	}
	sessionResolver := newCwdResolver(freshState, opts.AuthURL, opts.ServerKey, opts.ServerKeyProject, opts.ServerKeyAuthURL, now)
	preparedPolicy := freshProject.Policy
	if !sourceConsented(sp.source, opts, preparedPolicy.Global()) {
		skipped(SkipNotSelected)
		return false, nil
	}

	start := sessionEvent(ProgressSessionStart, b, sp, "")
	start.Index, start.Total = idx, total
	report(start)

	var resumeMax time.Time
	if prev, ok := st.InProgress[sp.key]; ok && !prev.SourceModTime.IsZero() && preSnap.modTime.After(prev.SourceModTime) {
		resumeMax = prev.SourceModTime
	}

	lastCheckProject := freshProject
	lastOrgEpochs := orgEpochSnapshot(freshState.Projects, freshProject.OrganizationID, freshProject.AuthURL)
	beforeAttempt := func(attemptCtx context.Context) error {
		curNow := nowFn()
		snap, statSkip, statErr := statSession(attemptCtx, sp.source, sp.file, sp.companions)
		if statErr != nil {
			return statErr
		}
		if statSkip != "" {
			return &preAttemptStopError{skipReason: statSkip, reason: "session transcript changed or removed during upload", active: true}
		}
		if snap != preSnap || snapshotActive(curNow, snap, activeWindow) {
			return &preAttemptStopError{skipReason: SkipActive, reason: "session transcript modified during upload", active: true}
		}
		checkState, checkProject, checkSkip, checkReason, ok, fatalErr := recheckRouteProject(opts, b.project.EnrollmentID, curNow)
		if fatalErr != nil {
			return fatalErr
		}
		if !ok {
			return &preAttemptStopError{skipReason: checkSkip, reason: checkReason}
		}
		if checkState.StateID != freshState.StateID || checkState.ConsentGeneration != freshState.ConsentGeneration {
			return &preAttemptStopError{skipReason: SkipDeselected, reason: "project selections changed during upload; re-run to apply"}
		}
		if !routingPoliciesMatch(freshState, checkState, curNow) {
			return &preAttemptStopError{skipReason: SkipPolicyChanged, reason: "routing or content policy changed during upload; re-run to apply updated policy"}
		}
		if !sourceConsented(sp.source, opts, checkProject.Policy.Global()) {
			return &preAttemptStopError{skipReason: SkipPolicyChanged, reason: "the agent was deselected at setup during upload; re-run to apply"}
		}
		lastCheckProject = checkProject
		lastOrgEpochs = orgEpochSnapshot(checkState.Projects, checkProject.OrganizationID, checkProject.AuthURL)
		return nil
	}

	markedInProgress := false
	var stateSaveErr error
	totalRecs := 0
	var totalBytes int64
	chunker := NewChunkWriter(maxReqBytes, func(ch Chunk) error {
		if !markedInProgress {
			if err := beforeAttempt(ctx); err != nil {
				return err
			}
			st.MarkInProgress(sp.file.SourceSystem, sp.file.SessionID, nowFn(), sp.records, sp.estimatedBytes, preSnap.modTime)
			if err := SaveState(opts.StateDir, *st); err != nil {
				stateSaveErr = fmt.Errorf("save history state: %w", err)
				return stateSaveErr
			}
			markedInProgress = true
		}
		if err := pacer.Send(ctx, SendRequest{
			Endpoint:         endpoint,
			Path:             ch.Path,
			ProjectID:        b.project.ProjectID,
			Account:          opts.Account,
			ServerKey:        serverKey,
			Body:             ch.Body,
			BeforeAttempt:    beforeAttempt,
			FailOnSignInLost: opts.FailOnSignInLost,
			CheckSignInLost:  opts.CheckSignInLost,
		}); err != nil {
			return err
		}
		totalBytes += int64(len(ch.Body))
		return nil
	})

	readOpts := agents.HistoryReadOptions{
		IncludeSupplemental: true,
		ParentPresent:       parentPresentFor(st, held, sp.file.SourceSystem),
	}
	streamErr := sp.source.ReadHistory(ctx, sp.file, readOpts, func(seg agents.HistorySegment) error {
		if opts.PlanFirst {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if seg.RecordCount == 0 {
			return nil
		}
		target, ok, _ := sessionResolver.resolve(ctx, seg)
		if opts.PlanFirst {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if !ok || target.Project.EnrollmentID != b.project.EnrollmentID {
			return nil
		}
		prepared, n := prepareSegmentForUpload(seg, opts.Filter, preparedPolicy, buildStampOptions(opts, target, userIDFor), resumeMax)
		if n == 0 || prepared.Empty() {
			return nil
		}
		totalRecs += n
		return chunker.AddPrepared(prepared)
	})
	if streamErr == nil {
		streamErr = chunker.Flush()
	}
	if streamErr != nil {
		if stateSaveErr != nil {
			return true, stateSaveErr
		}
		if errors.Is(streamErr, context.Canceled) {
			sum.Interrupted = true
			return true, streamErr
		}
		if preStop, ok := errors.AsType[*preAttemptStopError](streamErr); ok {
			if preStop.active {
				skipped(preStop.skipReason)
				return false, nil
			}
			return stopRouteWithIssue(b, remaining, preStop.skipReason, preStop.reason, BlockPhaseUpload, report, sum), nil
		}
		if changed, ok := errors.AsType[*AccountChangedError](streamErr); ok {
			return true, changed
		}
		if retired, ok := errors.AsType[*SignInRetiredError](streamErr); ok {
			return true, retired
		}
		if lost, ok := errors.AsType[*SignInLostError](streamErr); ok {
			return true, lost
		}
		if lost, ok := errors.AsType[*OrgAccessLostError](streamErr); ok {
			orgBlocked[b.project.OrganizationID] = lost.Error()
			if opts.OnOrgAccessLost != nil {
				opts.OnOrgAccessLost(lastCheckProject.OrganizationID, lastCheckProject.AuthURL, lastOrgEpochs, nowFn().UTC())
			}
			return stopRouteWithIssue(b, remaining, SkipOrgAccessLost, lost.Error(), BlockPhaseUpload, report, sum), nil
		}
		if routeErr, ok := errors.AsType[*RouteError](streamErr); ok {
			return stopRouteWithIssue(b, remaining, SkipSendFailed, routeErr.Error(), BlockPhaseUpload, report, sum), nil
		}
		if perm, ok := errors.AsType[*PermanentError](streamErr); ok {
			if err := markSessionFailed(opts.StateDir, st, b, sp, perm, nowFn(), report, sum); err != nil || perm.Status == 0 {
				return err != nil, err
			}
			if b.rejected++; b.rejected >= maxConsecutiveRejections {
				reason := fmt.Sprintf("the server rejected %d sessions in a row (last: %s); fix the cause and run `terma history upload --retry-failed`", b.rejected, perm.Reason)
				return stopRouteWithIssue(b, remaining-1, SkipSendFailed, reason, BlockPhaseUpload, report, sum), nil
			}
			return false, nil
		}
		if !markedInProgress {
			if errors.Is(streamErr, fs.ErrNotExist) {
				skipped(SkipMissingFile)
			} else {
				skipped(SkipUnreadable)
			}
			return false, nil
		}
		return stopRouteWithIssue(b, remaining, SkipSendFailed, streamErr.Error(), BlockPhaseUpload, report, sum), nil
	}

	if totalRecs == 0 {
		if _, failed := st.IsFailed(sp.key); failed || st.IsInProgress(sp.key) {
			delete(st.InProgress, sp.key)
			delete(st.Failed, sp.key)
			if err := SaveState(opts.StateDir, *st); err != nil {
				return true, fmt.Errorf("save history state: %w", err)
			}
		}
		skipped(SkipEmptyAfterFilter)
		return false, nil
	}

	postSnap, statSkip, statErr := statSession(ctx, sp.source, sp.file, sp.companions)
	if statErr != nil {
		sum.Interrupted = true
		return true, statErr
	}
	if statSkip != "" {
		skipped(statSkip)
		return false, nil
	}
	if postSnap != preSnap || snapshotActive(nowFn(), postSnap, activeWindow) {
		skipped(SkipActive)
		return false, nil
	}

	st.MarkDone(sp.file.SourceSystem, sp.file.SessionID, nowFn(), totalRecs, totalBytes)
	if err := SaveState(opts.StateDir, *st); err != nil {
		return true, fmt.Errorf("save history state: %w", err)
	}
	b.rejected = 0
	sum.SentSessions++
	sum.SentRecords += totalRecs
	sum.SentBytes += totalBytes
	done := sessionEvent(ProgressSessionDone, b, sp, "")
	done.Index, done.Total, done.Records, done.Bytes = idx, total, totalRecs, totalBytes
	report(done)
	return false, nil
}

func changedWithin(now, mod time.Time, window time.Duration) bool {
	return window > 0 && now.Sub(mod) < window
}

func stopRouteWithIssue(b *routeBucket, remaining int, skipReason, reason, phase string, report func(ProgressEvent), sum *Summary) bool {
	sum.addSkippedSession(skipReason, remaining)
	sum.ProjectIssues = append(sum.ProjectIssues, ProjectIssue{
		EnrollmentID: b.project.EnrollmentID,
		ProjectID:    b.project.ProjectID,
		ProjectLabel: b.label,
		Skipped:      remaining,
		Reason:       reason,
	})
	report(ProgressEvent{
		Kind:         ProgressRouteBlocked,
		RouteLabel:   b.label,
		EnrollmentID: b.project.EnrollmentID,
		ProjectID:    b.project.ProjectID,
		Reason:       reason,
		SkipReason:   skipReason,
		Phase:        phase,
		Skipped:      remaining,
	})
	return true
}

func markSessionFailed(
	stateDir string,
	st *RouteState,
	b *routeBucket,
	sp *routeSessionPlan,
	perm *PermanentError,
	at time.Time,
	report func(ProgressEvent),
	sum *Summary,
) error {
	st.MarkFailed(sp.file.SourceSystem, sp.file.SessionID, at, perm.Reason, perm.Rejected)
	if err := SaveState(stateDir, *st); err != nil {
		return fmt.Errorf("save history state: %w", err)
	}
	sum.Failed = append(sum.Failed, FailedSession{
		EnrollmentID:    b.project.EnrollmentID,
		ProjectID:       b.project.ProjectID,
		ProjectLabel:    b.label,
		SourceSystem:    sp.file.SourceSystem,
		SessionID:       sp.file.SessionID,
		Reason:          perm.Reason,
		RejectedRecords: perm.Rejected,
		FailedAt:        at.UTC(),
	})
	failed := sessionEvent(ProgressSessionFailed, b, sp, "")
	failed.Reason = perm.Reason
	report(failed)
	return nil
}

func resolveRouteServerKey(opts Options, b *routeBucket, totalSkip int, phase string, report func(ProgressEvent), sum *Summary) (string, bool) {
	if !opts.ServerKey || opts.ServerKeyFor == nil {
		return "", true
	}
	key, err := opts.ServerKeyFor(b.project.ProjectID)
	if err == nil && key != "" {
		return key, true
	}
	reason := "no server key available for this project"
	if err != nil {
		reason = err.Error()
	}
	stopRouteWithIssue(b, totalSkip, SkipSendFailed, reason, phase, report, sum)
	return "", false
}

func filterHeldCandidates(
	ctx context.Context,
	opts Options,
	freshState routing.State,
	b *routeBucket,
	st *RouteState,
	candidateQueue, resumeQueue []*routeSessionPlan,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
) (upload []*routeSessionPlan, held int, heldSet HeldSet, orgBlockedRoute bool, err error) {
	ids := make([]string, 0, len(candidateQueue))
	for _, sp := range candidateQueue {
		ids = append(ids, sp.file.SessionID)
	}
	report(ProgressEvent{Kind: ProgressHoldings, RouteLabel: b.label, EnrollmentID: b.project.EnrollmentID, ProjectID: b.project.ProjectID, Total: len(ids)})
	ids = append(ids, referencedParentIDs(ids, candidateQueue, resumeQueue)...)
	resumed := len(resumeQueue)
	if opts.Holdings == nil {
		stopRouteWithIssue(b, len(candidateQueue), SkipHoldingsFailed, "holdings check is unavailable", BlockPhasePlan, report, sum)
		return nil, 0, HeldSet{}, false, nil
	}
	orgEpochs := orgEpochSnapshot(freshState.Projects, b.project.OrganizationID, b.project.AuthURL)
	heldSet, err = opts.Holdings.Check(ctx, b.project, ids)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			sum.Interrupted = true
			return nil, 0, HeldSet{}, false, err
		}
		if changed, ok := errors.AsType[*AccountChangedError](err); ok {
			return nil, 0, HeldSet{}, false, changed
		}
		apiErr, isAPI := errors.AsType[*api.Error](err)
		if !opts.ServerKey || !opts.PlanFirst {
			if errors.Is(err, auth.ErrSignInRetired) || (isAPI && apiErr.SignInRetired()) {
				if opts.FailOnSignInLost && opts.CheckSignInLost != nil {
					if confirmed := opts.CheckSignInLost(ctx, opts.Account); confirmed != nil {
						return nil, 0, HeldSet{}, false, confirmed
					}
				} else {
					return nil, 0, HeldSet{}, false, &SignInRetiredError{Detail: err.Error()}
				}
			} else if opts.FailOnSignInLost {
				if fatal := signInGoneError(err); fatal != nil {
					if opts.CheckSignInLost == nil {
						return nil, 0, HeldSet{}, false, fatal
					}
					if confirmed := opts.CheckSignInLost(ctx, opts.Account); confirmed != nil {
						return nil, 0, HeldSet{}, false, confirmed
					}
				}
			}
		}
		if isAPI && apiErr.OrgNotAccessible() {
			orgBlocked[b.project.OrganizationID] = apiErr.Error()
			if opts.OnOrgAccessLost != nil {
				opts.OnOrgAccessLost(b.project.OrganizationID, b.project.AuthURL, orgEpochs, nowFn().UTC())
			}
			stopRouteWithIssue(b, resumed+len(candidateQueue), SkipOrgAccessLost, apiErr.Error(), BlockPhasePlan, report, sum)
			return nil, 0, HeldSet{}, true, nil
		}
		stopRouteWithIssue(b, len(candidateQueue), SkipHoldingsFailed, fmt.Sprintf("holdings check failed: %v", err), BlockPhasePlan, report, sum)
		return nil, 0, HeldSet{}, false, nil
	}

	uploadedHere := uploadedHereBy(st, resumeQueue)
	for _, sp := range candidateQueue {
		if heldSet.Contains(sp.file.SourceSystem, sp.file.SessionID) || heldThroughAncestor(sp, heldSet, uploadedHere) {
			sum.addSkippedSession(SkipAlreadyHeld, 1)
			held++
			continue
		}
		upload = append(upload, sp)
	}
	return upload, held, heldSet, false, nil
}
