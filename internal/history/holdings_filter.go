package history

import (
	"context"
	"errors"
	"fmt"
	"time"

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
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
) (upload []*routeSessionPlan, held int, heldSet HeldSet, orgBlockedRoute bool, stopped bool, err error) {
	ids := make([]string, 0, len(candidateQueue))
	for _, sp := range candidateQueue {
		ids = append(ids, sp.file.SessionID)
	}
	report(ProgressEvent{Kind: ProgressHoldings, RouteLabel: b.label, EnrollmentID: b.project.EnrollmentID, ProjectID: b.project.ProjectID, Total: len(ids)})
	ids = append(ids, referencedParentIDs(ids, candidateQueue, resumeQueue)...)
	resumed := len(resumeQueue)
	failSkip := len(candidateQueue)
	if resumeWaitsOnCandidates {
		failSkip += resumed
	}
	if opts.Holdings == nil {
		stopRouteRetryable(b, failSkip, SkipHoldingsFailed, "holdings check is unavailable", BlockPhasePlan, false, report, sum)
		return nil, 0, HeldSet{}, false, true, nil
	}
	orgEpochs := orgEpochSnapshot(freshState.Projects, b.project.OrganizationID, b.project.AuthURL)
	heldSet, err = opts.Holdings.Check(withHoldingsRecheck(ctx, holdingsRouteRecheck(opts, freshState, b.project.EnrollmentID, nowFn)), b.project, ids)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			sum.Interrupted = true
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
				opts.OnOrgAccessLost(b.project.OrganizationID, b.project.AuthURL, orgEpochs, nowFn().UTC())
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
