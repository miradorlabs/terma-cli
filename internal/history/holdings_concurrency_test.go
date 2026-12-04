package history

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestHoldingsAskForTheBasicViewInParallelChunks(t *testing.T) {
	t.Parallel()
	var inFlight, peak, calls atomic.Int32
	var mu sync.Mutex
	views := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for prev := peak.Load(); cur > prev && !peak.CompareAndSwap(prev, cur); prev = peak.Load() {
		}
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		views[r.URL.Query().Get("view")] = true
		mu.Unlock()
		var sessions []map[string]any
		for _, clause := range strings.Split(r.URL.Query().Get("filter"), " OR ") {
			id := strings.TrimSuffix(strings.TrimPrefix(clause, `session_id="`), `"`)
			if strings.HasSuffix(id, "0") {
				sessions = append(sessions, map[string]any{"source_system": "claude", "session_id": id})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"project_id": "p1",
			"sessions":   append([]map[string]any{}, sessions...),
			"pagination": map[string]any{"page": 1, "per_page": 200, "total": len(sessions), "total_pages": 1},
		})
	}))
	defer srv.Close()
	var ids []string
	for i := range 400 {
		ids = append(ids, fmt.Sprintf("sess-%03d", i))
	}
	checker := &APIHoldingsChecker{ClientFor: historyAPIClient(srv)}
	held, err := checker.Check(context.Background(), routing.Project{ProjectID: "p1"}, ids)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 6 {
		t.Fatalf("calls = %d, want 6 chunks of up to %d IDs", calls.Load(), HoldingsChunkSize)
	}
	if p := peak.Load(); p < 2 || p > holdingsWorkers {
		t.Fatalf("peak in-flight = %d, want 2..%d", p, holdingsWorkers)
	}
	if len(views) != 1 || !views["basic"] {
		t.Fatalf("views = %v, want every request to ask for view=basic", views)
	}
	for _, id := range ids {
		if want := strings.HasSuffix(id, "0"); held.Contains("claude", id) != want {
			t.Fatalf("held %s = %v, want %v", id, !want, want)
		}
	}
}

func TestHoldingsReturnTheFailingChunksErrorNotACancel(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if strings.Contains(r.URL.Query().Get("filter"), "sess-000") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"FORBIDDEN","message":"no"}}`))
			return
		}
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"project_id": "p1", "sessions": []any{},
			"pagination": map[string]any{"page": 1, "per_page": 200, "total": 0, "total_pages": 1},
		})
	}))
	defer srv.Close()
	var ids []string
	for i := range 400 {
		ids = append(ids, fmt.Sprintf("sess-%03d", i))
	}
	checker := &APIHoldingsChecker{ClientFor: historyAPIClient(srv)}
	_, err := checker.Check(context.Background(), routing.Project{ProjectID: "p1"}, ids)
	if err == nil || !strings.Contains(err.Error(), "403") && !strings.Contains(err.Error(), "no") {
		t.Fatalf("err = %v, want the 403 from the failing chunk", err)
	}
	if calls.Load() > 5 {
		t.Fatalf("calls = %d, want the remaining chunks cancelled after the failure", calls.Load())
	}
}

func TestHoldingsChunksWaitOutTheLongestRetryAfter(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var longSet time.Time
	shortArrived := make(chan struct{})
	var shortOnce sync.Once
	retries := map[string]time.Time{}
	seen := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filter := r.URL.Query().Get("filter")
		chunk := "other"
		switch {
		case strings.Contains(filter, "sess-000"):
			chunk = "short"
		case strings.Contains(filter, "sess-100"):
			chunk = "long"
		}
		mu.Lock()
		seen[chunk]++
		n := seen[chunk]
		if n == 2 {
			retries[chunk] = time.Now()
		}
		mu.Unlock()
		if chunk == "short" && n == 1 {
			shortOnce.Do(func() { close(shortArrived) })
		}
		if chunk == "long" && n == 1 {
			<-shortArrived
			mu.Lock()
			longSet = time.Now()
			mu.Unlock()
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if chunk == "short" && n == 1 {
			time.Sleep(200 * time.Millisecond)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"project_id": "p1", "sessions": []any{},
			"pagination": map[string]any{"page": 1, "per_page": 200, "total": 0, "total_pages": 1},
		})
	}))
	defer srv.Close()
	var ids []string
	for i := range 150 {
		ids = append(ids, fmt.Sprintf("sess-%03d", i))
	}
	checker := &APIHoldingsChecker{ClientFor: historyAPIClient(srv), Rand: func() float64 { return 0 }}
	if _, err := checker.Check(context.Background(), routing.Project{ProjectID: "p1"}, ids); err != nil {
		t.Fatal(err)
	}
	if gap := retries["short"].Sub(longSet); gap < 2800*time.Millisecond {
		t.Fatalf("the 1s chunk retried %v after the other chunk's 3s 429, want it held until the longer wait ends", gap)
	}
}

func TestParallelDiscoveryScanMatchesTheSerialScan(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	src := &concurrencyProbeSource{stubHistorySource: numberedSessions(repo, 24, now)}
	for i := range src.files {
		switch i % 6 {
		case 1:
			src.files[i].Active = true
		case 2:
			src.files[i].OutsideSince = true
		case 3:
			src.files[i].ParentSessionID = src.files[i-1].SessionID
		}
	}
	state := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	consented := func(bool) bool { return true }
	resolver := newCwdResolver(state, "", false, "", "", now)
	parallel := scanHistoryFiles(context.Background(), src, src.files, map[string]bool{}, resolver, consented)
	bySession, children := indexBySession(src.files), buildChildrenMap(src.files)
	for i, f := range src.files {
		want := scanHistoryFile(context.Background(), src, f, bySession, children, map[string]bool{}, newCwdResolver(state, "", false, "", "", now), consented)
		got := parallel(i)
		if got.key != want.key || got.skip != want.skip || len(got.segs) != len(want.segs) || len(got.companions) != len(want.companions) || (got.err == nil) != (want.err == nil) {
			t.Fatalf("file %d: parallel %+v, serial %+v", i, got, want)
		}
		for j := range got.segs {
			if got.segs[j].ok != want.segs[j].ok || got.segs[j].target.Project.EnrollmentID != want.segs[j].target.Project.EnrollmentID {
				t.Fatalf("file %d segment %d differs: %+v vs %+v", i, j, got.segs[j], want.segs[j])
			}
		}
	}
	if src.peak.Load() < 2 {
		t.Fatalf("peak concurrent reads = %d, want discovery to read files in parallel", src.peak.Load())
	}
}

type concurrencyProbeSource struct {
	*stubHistorySource
	inFlight, peak atomic.Int32
}

func (s *concurrencyProbeSource) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	cur := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)
	for prev := s.peak.Load(); cur > prev && !s.peak.CompareAndSwap(prev, cur); prev = s.peak.Load() {
	}
	time.Sleep(5 * time.Millisecond)
	return s.stubHistorySource.ReadHistory(ctx, file, opts, emit)
}

func TestKeepaliveFromSeveralWorkersFiresOncePerInterval(t *testing.T) {
	t.Parallel()
	clock := newFakeKeepaliveClock()
	k, log := newFakeKeepalive(clock)
	clock.Advance(keepaliveInterval)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { k.fire(RetryWaitEvent{Phase: RetryPhaseUpload}) })
	}
	wg.Wait()
	if len(log.events) != 1 {
		t.Fatalf("keepalives = %d, want 1 when four workers come due together", len(log.events))
	}
}
