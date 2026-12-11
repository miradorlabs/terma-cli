package history

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestHoldingsRetryStopsWhenTheProjectIsDeselectedDuringTheWait(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusTooManyRequests, http.StatusRequestTimeout, http.StatusBadGateway, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			testHoldingsDeselectedDuringRetry(t, status)
		})
	}
}

func testHoldingsDeselectedDuringRetry(t *testing.T, status int) {
	t.Helper()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	hsrv, calls, _ := holdingsServer(t, 1, status, "5")
	otlp, order := orderServer(t)
	state := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	opts := uploadOpts(t.TempDir(), state, otlp, now, numberedSessions(repo, 2, now))
	opts.Holdings = &APIHoldingsChecker{ClientFor: historyAPIClient(hsrv), Rand: func() float64 { return 0 },
		Sleep: func(context.Context, time.Duration) error { return nil }}
	opts.ReloadState = func() (routing.State, error) {
		if calls.Load() > 0 {
			return routing.State{Account: "acc1", StateID: "after"}, nil
		}
		return state, nil
	}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || len(order()) != 0 {
		t.Fatalf("holdings calls=%d sent=%v, want the request never retried for a deselected project", calls.Load(), order())
	}
	if sum.SkippedSessions[SkipDeselected] != 2 || len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].Retryable {
		t.Fatalf("skipped=%v issues=%+v, want both sessions stopped as deselected and not retryable", sum.SkippedSessions, sum.ProjectIssues)
	}
}

func TestHoldingsWaitersOnTheSharedGateRecheckBeforeCalling(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	c := &APIHoldingsChecker{
		Now:   func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil },
	}
	gate := &pauseGate{}
	gate.hold(clock.Add(10 * time.Second))
	stop := errors.New("project deselected")
	var rechecks, called atomic.Int32
	ctx := withHoldingsRecheck(context.Background(), func(context.Context) error {
		rechecks.Add(1)
		return stop
	})
	err := c.doHoldingsCall(ctx, nil, gate, func(context.Context) error {
		called.Add(1)
		return nil
	})
	if !errors.Is(err, stop) || rechecks.Load() != 1 || called.Load() != 0 {
		t.Fatalf("err=%v rechecks=%d calls=%d, want a sibling that waited on the gate to recheck and stop before calling", err, rechecks.Load(), called.Load())
	}
	rechecks.Store(0)
	if err := c.doHoldingsCall(ctx, nil, &pauseGate{}, func(context.Context) error { return nil }); err != nil || rechecks.Load() != 0 {
		t.Fatalf("err=%v rechecks=%d, want no recheck when nothing waited", err, rechecks.Load())
	}
}
