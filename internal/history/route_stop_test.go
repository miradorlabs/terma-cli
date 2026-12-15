package history

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestTerminalRouteStopsAreNotRetryable(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		status    int
		retryable bool
	}{
		{http.StatusForbidden, false},
		{http.StatusNotFound, false},
		{http.StatusUnauthorized, false},
		{http.StatusMethodNotAllowed, false},
	} {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.WriteHeader(tc.status)
		}))
		opts := uploadOpts(t.TempDir(), singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, numberedSessions(repo, 2, now))
		opts.Transport.MaxRetries = 1
		sum, err := Upload(context.Background(), opts)
		srv.Close()
		if err != nil {
			t.Fatalf("HTTP %d: %v", tc.status, err)
		}
		if len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].Retryable != tc.retryable {
			t.Fatalf("HTTP %d: issues=%+v, want one issue with retryable=%v", tc.status, sum.ProjectIssues, tc.retryable)
		}
	}
}

func TestRefusedProjectStopIsTerminalButOtherBlocksRetry(t *testing.T) {
	t.Parallel()
	if retryableStop(SkipProjectBlockedPrefix + string(routing.Refused)) {
		t.Fatal("a refused project must not be retried forever")
	}
	for _, s := range []routing.ProjectState{routing.Suspended, routing.Expired, routing.SignInNeeded} {
		if !retryableStop(SkipProjectBlockedPrefix + string(s)) {
			t.Fatalf("%s should stay retryable", s)
		}
	}
	for _, skip := range []string{SkipSendFailed, SkipHoldingsFailed, SkipPolicyChanged} {
		if !retryableStop(skip) {
			t.Fatalf("%s should stay retryable", skip)
		}
	}
}
