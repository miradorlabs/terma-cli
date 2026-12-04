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
