package history

import (
	"context"
	"errors"
	"io/fs"
	"time"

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
	l *routeLedger,
	sp *routeSessionPlan,
	pacer *RoutePacer,
	endpoint, serverKey string,
	activeWindow time.Duration,
	maxReqBytes, idx, total int,
	userIDFor func(routing.Project, string) string,
	nowFn func() time.Time,
	held HeldSet,
) (*routeStop, error) {
	b := l.b
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	preSnap, statSkip, statErr := statSession(ctx, sp.source, sp.file, sp.companions)
	if statErr != nil {
		return nil, statErr
	}
	if statSkip != "" {
		l.skip(sp, statSkip)
		return nil, nil
	}
	now := nowFn()
	if snapshotActive(now, preSnap, activeWindow) {
		l.skip(sp, SkipActive)
		return nil, nil
	}

	freshState, freshProject, skipReason, reasonDetail, ok, fatalErr := recheckRouteProject(opts, b.project.EnrollmentID, now)
	if fatalErr != nil {
		return nil, fatalErr
	}
	if !ok {
		return &routeStop{skipReason: skipReason, reason: reasonDetail}, nil
	}
	if len(sp.unknownCwds) != 0 && !routingPoliciesMatch(opts.State, freshState, now) {
		return &routeStop{skipReason: SkipPolicyChanged, reason: "routing or content policy changed after discovery; re-run to apply updated policy"}, nil
	}
	sessionResolver := newCwdResolver(freshState, opts.AuthURL, opts.ServerKey, opts.ServerKeyProject, opts.ServerKeyAuthURL, now)
	sessionResolver.worktrees = opts.worktrees
	preparedPolicy := freshProject.Policy
	if !sourceConsented(sp.source, opts, preparedPolicy.Global()) {
		l.skip(sp, SkipNotSelected)
		return nil, nil
	}

	resumeMax, cp := l.start(sp, idx, total, preSnap.modTime)
	cp = cp.withDefaults(opts.Version)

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
		if !sp.stillMissing(attemptCtx, opts.worktrees) {
			if err := attemptCtx.Err(); err != nil {
				return err
			}
			return &preAttemptStopError{skipReason: SkipActive, reason: "working directory changed during upload", active: true}
		}
		lastCheckProject = checkProject
		lastOrgEpochs = orgEpochSnapshot(checkState.Projects, checkProject.OrganizationID, checkProject.AuthURL)
		return nil
	}

	env := &attemptEnv{
		opts:          opts,
		l:             l,
		sp:            sp,
		pacer:         pacer,
		endpoint:      endpoint,
		serverKey:     serverKey,
		maxReqBytes:   maxReqBytes,
		userIDFor:     userIDFor,
		nowFn:         nowFn,
		held:          held,
		resolver:      sessionResolver,
		policy:        preparedPolicy,
		resumeMax:     resumeMax,
		preSnap:       preSnap,
		beforeAttempt: beforeAttempt,
	}
	att := env.run(ctx, cp)
	if att.mismatched() {
		cp = checkpointState{target: TargetChunkBytes, stamp: opts.Version}
		if err := l.resetCheckpoint(sp, cp); err != nil {
			return nil, err
		}
		att = env.run(ctx, cp)
	}
	streamErr, stateSaveErr, callbackErr := att.err, att.stateSaveErr, att.callbackErr
	markedInProgress, fromSend := att.markedInProgress, att.fromSend
	if streamErr != nil {
		if stateSaveErr != nil {
			return nil, stateSaveErr
		}
		err := streamErr
		if callbackErr != nil {
			err = callbackErr
		}
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		if preStop, ok := errors.AsType[*preAttemptStopError](err); ok {
			if preStop.active {
				l.skip(sp, preStop.skipReason)
				return nil, nil
			}
			return &routeStop{skipReason: preStop.skipReason, reason: preStop.reason}, nil
		}
		if changed, ok := errors.AsType[*AccountChangedError](err); ok {
			return nil, changed
		}
		if retired, ok := errors.AsType[*SignInRetiredError](err); ok {
			return nil, retired
		}
		if lost, ok := errors.AsType[*SignInLostError](err); ok {
			return nil, lost
		}
		if lost, ok := errors.AsType[*OrgAccessLostError](err); ok {
			l.orgAccessLost(opts, lost, lastCheckProject.OrganizationID, lastCheckProject.AuthURL, lastOrgEpochs, nowFn().UTC())
			return &routeStop{skipReason: SkipOrgAccessLost, reason: lost.Error()}, nil
		}
		if routeErr, ok := errors.AsType[*RouteError](err); ok {
			return &routeStop{skipReason: SkipSendFailed, reason: routeErr.Error(), terminal: true}, nil
		}
		if perm, ok := errors.AsType[*PermanentError](err); ok {
			return l.failed(ctx, sp, perm, nowFn())
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if fromSend {
			if transErr, ok := errors.AsType[*TransientError](err); ok && transErr.strike && markedInProgress {
				if skipped, statErr := skipIfTranscriptChanged(ctx, l, sp, preSnap, activeWindow, nowFn); statErr != nil || skipped {
					return nil, statErr
				}
				return l.recordSendFailure(ctx, sp, transErr, nowFn())
			}
			return &routeStop{skipReason: SkipSendFailed, reason: err.Error()}, nil
		}
		if !markedInProgress {
			if errors.Is(err, fs.ErrNotExist) {
				l.skip(sp, SkipMissingFile)
			} else {
				l.skip(sp, SkipUnreadable)
			}
			return nil, nil
		}
		if skipped, statErr := skipIfTranscriptChanged(ctx, l, sp, preSnap, activeWindow, nowFn); statErr != nil || skipped {
			return nil, statErr
		}
		return l.failed(ctx, sp, &PermanentError{Reason: err.Error()}, nowFn())
	}

	l.droppedRecords(att.dropped)
	if att.emittedRecs == 0 {
		if errors.Is(context.Cause(ctx), errWorkerStopped) {
			return nil, ctx.Err()
		}
		if ctx.Err() != nil {
			l.skip(sp, SkipEmptyAfterFilter)
			return nil, nil
		}
		return nil, l.emptied(sp)
	}

	if skipped, statErr := skipIfTranscriptChanged(ctx, l, sp, preSnap, activeWindow, nowFn); statErr != nil || skipped {
		return nil, statErr
	}
	return nil, l.done(sp, idx, total, att.emittedRecs, att.emittedBytes, att.offsets, nowFn())
}

func skipIfTranscriptChanged(ctx context.Context, l *routeLedger, sp *routeSessionPlan, preSnap fileSnapshot, activeWindow time.Duration, nowFn func() time.Time) (bool, error) {
	snap, statSkip, statErr := statSession(ctx, sp.source, sp.file, sp.companions)
	if statErr != nil {
		return false, statErr
	}
	if statSkip != "" {
		l.skip(sp, statSkip)
		return true, nil
	}
	if snap != preSnap || snapshotActive(nowFn(), snap, activeWindow) {
		l.skip(sp, SkipActive)
		return true, nil
	}
	return false, nil
}

func changedWithin(now, mod time.Time, window time.Duration) bool {
	return window > 0 && now.Sub(mod) < window
}

func stopRouteWithIssue(b *routeBucket, remaining int, skipReason, reason, phase string, report func(ProgressEvent), sum *Summary) bool {
	return stopRouteRetryable(b, remaining, skipReason, reason, phase, retryableStop(skipReason), report, sum)
}

func recordSessionFailed(
	b *routeBucket,
	sp *routeSessionPlan,
	perm *PermanentError,
	at time.Time,
	report func(ProgressEvent),
	sum *Summary,
) {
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
}
