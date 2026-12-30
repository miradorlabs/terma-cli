package history

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	DeferredUnreadableRoot   = "unreadable_root"
	DeferredDiscoveryBlocked = "discovery_blocked"
)

func retryableStop(skipReason string) bool {
	switch {
	case skipReason == SkipSendFailed, skipReason == SkipHoldingsFailed, skipReason == SkipPolicyChanged:
		return true
	case skipReason == SkipProjectBlockedPrefix+string(routing.Refused):
		return false
	case strings.HasPrefix(skipReason, SkipProjectBlockedPrefix):
		return true
	}
	return false
}

func retryableHoldingsError(err error) bool {
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok {
		return true
	}
	switch apiErr.StatusCode {
	case http.StatusTooManyRequests, http.StatusRequestTimeout:
		return true
	}
	return apiErr.StatusCode >= 500 || fromNetwork(apiErr.StatusCode, apiErr.WebPage)
}

func refusedStatus(code int) bool {
	return code == http.StatusForbidden || code == http.StatusNotFound || code == http.StatusMethodNotAllowed
}

func stopRouteRefused(b *routeBucket, remaining int, skipReason, reason, phase string, at time.Time, report func(ProgressEvent), sum *Summary) {
	stopRouteRetryable(b, remaining, skipReason, reason, phase, false, report, sum)
	sum.ProjectIssues[len(sum.ProjectIssues)-1].RefusedAt = at
}

func stopRouteRetryable(b *routeBucket, remaining int, skipReason, reason, phase string, retryable bool, report func(ProgressEvent), sum *Summary) bool {
	sum.addSkippedSession(skipReason, remaining)
	sum.ProjectIssues = append(sum.ProjectIssues, ProjectIssue{
		EnrollmentID: b.project.EnrollmentID,
		ProjectID:    b.project.ProjectID,
		ProjectLabel: b.label,
		Skipped:      remaining,
		Reason:       reason,
		Retryable:    retryable,
	})
	b.markStopped(skipReason, len(sum.ProjectIssues)-1)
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

func (b *routeBucket) markStopped(skipReason string, issueIdx int) {
	if b.carry == nil {
		b.carry = &routeCarry{}
	}
	if !b.carry.stopped {
		b.carry.stopped, b.carry.stopSkipReason, b.carry.stopIssueIdx = true, skipReason, issueIdx
	}
}

func (s *Summary) addDeferred(kind, sourceSystem, id string) {
	item := DeferredItem{Kind: kind, SourceSystem: sourceSystem, ID: id}
	i, found := slices.BinarySearchFunc(s.DeferredItems, item, compareDeferred)
	if !found {
		s.DeferredItems = slices.Insert(s.DeferredItems, i, item)
	}
}

func compareDeferred(a, b DeferredItem) int {
	return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.SourceSystem, b.SourceSystem), strings.Compare(a.ID, b.ID))
}
