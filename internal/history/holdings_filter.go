package history

import (
	"context"
	"errors"
	"fmt"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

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
	stopRouteRetryable(b, totalSkip, SkipSendFailed, reason, phase, false, report, sum)
	return "", false
}

func filterHeldCandidates(
	ctx context.Context,
	opts Options,
	freshState routing.State,
	b *routeBucket,
	st *RouteState,
	candidateQueue, resumeQueue []*routeSessionPlan,
	resumeWaitsOnCandidates bool,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
) (upload []*routeSessionPlan, held int, heldSet HeldSet, orgBlockedRoute bool, stopped bool, err error) {
	ids := holdingsIDs(b, candidateQueue, resumeQueue, report)
	orgEpochs := orgEpochSnapshot(freshState.Projects, b.project.OrganizationID, b.project.AuthURL)
	var result HeldSet
	var lookupErr error
	if opts.Holdings != nil {
		result, lookupErr = checkCandidateHoldings(ctx, opts, b, ids)
	}
	return applyHoldings(ctx, opts, orgEpochs, b, st, candidateQueue, resumeQueue, resumeWaitsOnCandidates, report, orgBlocked, sum, result, lookupErr)
}

func holdingsIDs(b *routeBucket, candidateQueue, resumeQueue []*routeSessionPlan, report func(ProgressEvent)) []string {
	ids := make([]string, 0, len(candidateQueue))
	for _, sp := range candidateQueue {
		ids = append(ids, sp.file.SessionID)
	}
	report(ProgressEvent{Kind: ProgressHoldings, RouteLabel: b.label, EnrollmentID: b.project.EnrollmentID, ProjectID: b.project.ProjectID, Total: len(ids)})
	ids = append(ids, referencedParentIDs(ids, candidateQueue, resumeQueue)...)
	return ids
}

func applyHoldings(
	ctx context.Context,
	opts Options,
	orgEpochs map[string]int64,
	b *routeBucket,
	st *RouteState,
	candidateQueue, resumeQueue []*routeSessionPlan,
	resumeWaitsOnCandidates bool,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
	result HeldSet, lookupErr error,
) (upload []*routeSessionPlan, held int, heldSet HeldSet, orgBlockedRoute bool, stopped bool, err error) {
	heldSet, err = result, lookupErr
	resumed := len(resumeQueue)
	failSkip := len(candidateQueue)
	if resumeWaitsOnCandidates {
		failSkip += resumed
	}
	if opts.Holdings == nil {
		stopRouteRetryable(b, failSkip, SkipHoldingsFailed, "holdings check is unavailable", BlockPhasePlan, false, report, sum)
		return nil, 0, HeldSet{}, false, true, nil
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			sum.Interrupted = true
			return nil, 0, HeldSet{}, false, true, err
		}
		if errors.Is(err, ErrSetupLost) || errors.Is(err, ErrYielded) {
			return nil, 0, HeldSet{}, false, true, err
		}
		if changed, ok := errors.AsType[*AccountChangedError](err); ok {
			return nil, 0, HeldSet{}, false, true, changed
		}
		if lost, ok := errors.AsType[*SignInLostError](err); ok {
			return nil, 0, HeldSet{}, false, true, lost
		}
		if retired, ok := errors.AsType[*SignInRetiredError](err); ok {
			return nil, 0, HeldSet{}, false, true, retired
		}
		if stop, ok := errors.AsType[*holdingsRecheckStop](err); ok {
			stopRouteRetryable(b, failSkip, stop.skipReason, stop.reason, BlockPhasePlan, retryableStop(stop.skipReason), report, sum)
			return nil, 0, HeldSet{}, false, true, nil
		}
		apiErr, isAPI := errors.AsType[*api.Error](err)
		if !opts.ServerKey || !opts.PlanFirst {
			if errors.Is(err, auth.ErrSignInRetired) || (isAPI && apiErr.SignInRetired()) {
				if opts.FailOnSignInLost && opts.CheckSignInLost != nil {
					if confirmed := opts.CheckSignInLost(ctx, opts.Account); confirmed != nil {
						return nil, 0, HeldSet{}, false, true, confirmed
					}
				} else {
					return nil, 0, HeldSet{}, false, true, &SignInRetiredError{Detail: err.Error()}
				}
			} else if opts.FailOnSignInLost {
				if fatal := signInGoneError(err); fatal != nil {
					if opts.CheckSignInLost == nil {
						return nil, 0, HeldSet{}, false, true, fatal
					}
					if confirmed := opts.CheckSignInLost(ctx, opts.Account); confirmed != nil {
						return nil, 0, HeldSet{}, false, true, confirmed
					}
				}
			}
		}
		if isAPI && apiErr.OrgNotAccessible() {
			orgBlocked[b.project.OrganizationID] = apiErr.Error()
			if opts.OnOrgAccessLost != nil {
				opts.OnOrgAccessLost(b.project.OrganizationID, b.project.AuthURL, orgEpochs, opts.Now().UTC())
			}
			stopRouteRetryable(b, resumed+len(candidateQueue), SkipOrgAccessLost, apiErr.Error(), BlockPhasePlan, false, report, sum)
			return nil, 0, HeldSet{}, true, true, nil
		}
		stopRouteRetryable(b, failSkip, SkipHoldingsFailed, fmt.Sprintf("holdings check failed: %v", err), BlockPhasePlan, retryableHoldingsError(err), report, sum)
		return nil, 0, HeldSet{}, false, true, nil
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
	return upload, held, heldSet, false, false, nil
}

type holdingsGuardKey struct{}

type holdingsGuard struct {
	global  bool
	byID    map[string][]*routeSessionPlan
	opts    Options
	recheck func(context.Context) error
}

func checkCandidateHoldings(ctx context.Context, opts Options, b *routeBucket, ids []string) (HeldSet, error) {
	byID := make(map[string][]*routeSessionPlan)
	protected := opts.ReviewUploads
	for _, sp := range b.sessions {
		protected = protected || sp.hasRouteEvidence()
		byID[sp.file.SessionID] = append(byID[sp.file.SessionID], sp)
		for _, id := range ancestorIDs(sp) {
			byID[id] = append(byID[id], sp)
		}
	}
	guard := &holdingsGuard{b.project.Policy.Global(), byID, opts, holdingsRouteRecheck(opts, b.project.EnrollmentID)}
	if protected {
		if err := guard.check(ctx, ids); err != nil {
			return HeldSet{}, err
		}
	}
	ctx = context.WithValue(ctx, holdingsGuardKey{}, guard)
	return opts.Holdings.Check(ctx, b.project, ids)
}

func guardHoldingsBatch(ctx context.Context, ids []string) context.Context {
	guard, ok := ctx.Value(holdingsGuardKey{}).(*holdingsGuard)
	if !ok {
		return ctx
	}
	return api.WithBeforeDataAttempt(ctx, func(ctx context.Context) error { return guard.check(ctx, ids) })
}

func (g *holdingsGuard) check(ctx context.Context, ids []string) error {
	check, err := g.guardInputs(ctx, ids)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &holdingsRecheckStop{skipReason: SkipPolicyChanged, reason: "history source changed before checking history"}
	}
	consented := make(map[string]bool)
	seen := make(map[*routeSessionPlan]bool)
	for _, id := range ids {
		for _, sp := range g.byID[id] {
			if seen[sp] {
				continue
			}
			seen[sp] = true
			source := sp.file.SourceSystem
			if sp.review != nil && !sp.currentInput(ctx, g.opts, sp.review.enrollment, check) || !sp.routeEvidenceValid(ctx, g.opts.worktrees) || !consented[source] && !sourceConsented(sp.source, g.opts, g.global) {
				if err := ctx.Err(); err != nil {
					return err
				}
				return &holdingsRecheckStop{skipReason: SkipPolicyChanged, reason: "working directory or agent selection changed before checking history"}
			}
			consented[source] = true
		}
	}
	return g.recheck(ctx)
}
