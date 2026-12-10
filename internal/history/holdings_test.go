package history

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func holdingsServer(t *testing.T, throttled int32, status int, retryAfter string) (*httptest.Server, *atomic.Int32, *sync.Map) {
	t.Helper()
	var calls atomic.Int32
	agents := &sync.Map{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		agents.Store(n, r.Header.Get("User-Agent"))
		if n <= throttled {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"project_id": "p1",
				"holdings":   []map[string]any{{"source_system": "claude", "session_id": "s1"}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"project_id": "p1",
			"sessions":   []map[string]any{{"source_system": "claude", "session_id": "s1"}},
			"pagination": map[string]any{"page": 1, "per_page": 200, "total": 1, "total_pages": 1},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, agents
}

func historyAPIClient(srv *httptest.Server) func(string) (*api.Client, error) {
	return func(string) (*api.Client, error) {
		return api.New(&config.Config{APIURL: srv.URL, AuthURL: srv.URL, APIKey: "sk"}, api.Options{Version: "9.9.9", UserAgentPrefix: "terma-history/"})
	}
}

func TestHoldingsWaitsOutThrottlesWithKeepalives(t *testing.T) {
	t.Parallel()
	srv, calls, agents := holdingsServer(t, 2, http.StatusTooManyRequests, "40")
	clock := newFakeKeepaliveClock()
	k, log := newFakeKeepalive(clock)
	checker := &APIHoldingsChecker{ClientFor: historyAPIClient(srv), Keepalive: k, Sleep: clock.Sleep, Rand: func() float64 { return 0 }}
	start := clock.Now()
	held, err := checker.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	if !held.Contains("claude", "s1") || calls.Load() != 3 {
		t.Fatalf("held=%v calls=%d, want s1 held after 3 calls", held, calls.Load())
	}
	if waited := clock.Now().Sub(start); waited != 80*time.Second {
		t.Fatalf("waited %v, want two 40s waits", waited)
	}
	if len(log.events) != 2 || log.events[0].Elapsed != 30*time.Second || log.events[1].Elapsed != 20*time.Second {
		t.Fatalf("keepalives = %+v, want one at 30s and one at 60s", log.events)
	}
	for _, ev := range log.events {
		if ev.Phase != RetryPhaseHoldings || ev.Status != http.StatusTooManyRequests || ev.Wait != 40*time.Second {
			t.Fatalf("keepalive = %+v, want holdings 429 wait 40s", ev)
		}
	}
	agents.Range(func(_, v any) bool {
		if v != "terma-history/9.9.9" {
			t.Errorf("holdings User-Agent = %v, want terma-history/9.9.9", v)
		}
		return true
	})
}

func TestHoldingsRetries503WithoutRetryAfter(t *testing.T) {
	t.Parallel()
	srv, calls, _ := holdingsServer(t, 3, http.StatusServiceUnavailable, "")
	var sleeps []time.Duration
	checker := &APIHoldingsChecker{ClientFor: historyAPIClient(srv), Rand: func() float64 { return 0 }, Sleep: func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}}
	if _, err := checker.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 4 || len(sleeps) != 3 || sleeps[0] != 5*time.Second || sleeps[1] != 10*time.Second || sleeps[2] != 20*time.Second {
		t.Fatalf("calls=%d sleeps=%v, want 4 calls and waits 5s 10s 20s", calls.Load(), sleeps)
	}
}

func TestHoldingsGivesUpWhenTheThrottleBudgetRunsOut(t *testing.T) {
	t.Parallel()
	srv, calls, _ := holdingsServer(t, 1000, http.StatusTooManyRequests, "60")
	var total time.Duration
	checker := &APIHoldingsChecker{ClientFor: historyAPIClient(srv), Rand: func() float64 { return 1 }, Sleep: func(_ context.Context, d time.Duration) error {
		total += d
		return nil
	}}
	_, err := checker.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"})
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok || apiErr.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("err = %T %v, want the 429 *api.Error", err, err)
	}
	if total > throttleWaitBudget || calls.Load() != 25 {
		t.Fatalf("waited %v over %d calls, want 24 waits of 75s within 30m", total, calls.Load())
	}
}

func TestHoldingsDoesNotRetryOtherErrors(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusInternalServerError, http.StatusForbidden, http.StatusBadRequest} {
		srv, calls, _ := holdingsServer(t, 1000, status, "1")
		checker := &APIHoldingsChecker{ClientFor: historyAPIClient(srv), Sleep: func(context.Context, time.Duration) error {
			t.Fatalf("HTTP %d must not wait", status)
			return nil
		}}
		if _, err := checker.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"}); err == nil || calls.Load() != 1 {
			t.Fatalf("HTTP %d: err=%v calls=%d, want an error after 1 call", status, err, calls.Load())
		}
	}
}
