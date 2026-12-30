package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func legacyHoldingsOnly(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == aiSessionsHoldingsPath {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	})
}

const platformHoldingsFixture = `{
    "holdings": [
      {
        "source_system": "claude",
        "session_id": "sess-uuid-1"
      }
    ],
    "project_id": "11111111-2222-3333-4444-555555555555"
  }`

const platformProject = "11111111-2222-3333-4444-555555555555"

type batchServer struct {
	mu       sync.Mutex
	posts    [][]string
	gets     int
	bodies   []string
	ctypes   []string
	postCode int
	respond  func(ids []string) string
}

func newBatchServer(t *testing.T, bs *batchServer) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == aiSessionsHoldingsPath {
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				SessionIDs []string `json:"session_ids"`
			}
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil || len(req.SessionIDs) == 0 || len(req.SessionIDs) > HoldingsBatchSize || len(raw) > 512<<10 {
				http.Error(w, `{"error":{"code":"INVALID_ARGUMENT","message":"bad"}}`, http.StatusBadRequest)
				return
			}
			bs.mu.Lock()
			bs.posts = append(bs.posts, req.SessionIDs)
			bs.bodies = append(bs.bodies, string(raw))
			bs.ctypes = append(bs.ctypes, r.Header.Get("Content-Type"))
			code, respond := bs.postCode, bs.respond
			bs.mu.Unlock()
			if code != 0 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"error":{"code":"X","message":"status"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if respond != nil {
				_, _ = io.WriteString(w, respond(req.SessionIDs))
				return
			}
			_, _ = io.WriteString(w, `{"holdings":[],"project_id":"`+platformProject+`"}`)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == aiSessionsPath {
			bs.mu.Lock()
			bs.gets++
			bs.mu.Unlock()
			var sessions []map[string]any
			for clause := range strings.SplitSeq(r.URL.Query().Get("filter"), " OR ") {
				id := strings.TrimSuffix(strings.TrimPrefix(clause, `session_id="`), `"`)
				if strings.HasPrefix(id, "held-") {
					sessions = append(sessions, map[string]any{"source_system": "claude", "session_id": id})
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"project_id": platformProject,
				"sessions":   append([]map[string]any{}, sessions...),
				"pagination": map[string]any{"page": 1, "per_page": 200, "total": len(sessions), "total_pages": 1},
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func batchChecker(srv *httptest.Server) *APIHoldingsChecker {
	return &APIHoldingsChecker{
		ClientFor: func(projectID string) (*api.Client, error) {
			return api.New(&config.Config{APIURL: srv.URL, AuthURL: srv.URL, APIKey: "sk"}, api.Options{Version: "1", ProjectID: projectID})
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
		Rand:  func() float64 { return 0 },
	}
}

func TestHoldingsBatchDecodesThePlatformFixture(t *testing.T) {
	t.Parallel()
	bs := &batchServer{respond: func([]string) string { return platformHoldingsFixture }}
	srv := newBatchServer(t, bs)
	held, err := batchChecker(srv).Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"sess-uuid-2", "sess-uuid-1", "sess-uuid-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !held.Contains("claude", "sess-uuid-1") || held.Contains("codex", "sess-uuid-1") || held.Contains("claude", "sess-uuid-2") {
		t.Fatalf("held = %+v, want only claude:sess-uuid-1", held)
	}
	if len(bs.posts) != 1 || bs.gets != 0 {
		t.Fatalf("posts=%d gets=%d, want one POST and no GET", len(bs.posts), bs.gets)
	}
	if got := bs.bodies[0]; got != `{"session_ids":["sess-uuid-1","sess-uuid-2"]}` {
		t.Fatalf("body = %s, want sorted deduplicated session_ids only", got)
	}
	if bs.ctypes[0] != "application/json" {
		t.Fatalf("content-type = %q", bs.ctypes[0])
	}
}

func TestHoldingsPresenceSkipsPartialLiveSession(t *testing.T) {
	t.Parallel()
	bs := &batchServer{respond: func([]string) string { return platformHoldingsFixture }}
	srv := newBatchServer(t, bs)
	held, err := batchChecker(srv).Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"sess-uuid-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !held.Contains("claude", "sess-uuid-1") {
		t.Fatal("a session the server holds any row for must count as held, even if only its live tail was sent")
	}
}

func TestHoldingsBatchSkipsBlankIDsAndSendsNothingWhenAllBlank(t *testing.T) {
	t.Parallel()
	bs := &batchServer{}
	srv := newBatchServer(t, bs)
	held, err := batchChecker(srv).Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"", "  ", "\t\n"})
	if err != nil || len(bs.posts) != 0 || bs.gets != 0 {
		t.Fatalf("err=%v posts=%d gets=%d, want no request for all-blank IDs", err, len(bs.posts), bs.gets)
	}
	if held.Contains("", "") {
		t.Fatal("blank held")
	}
	if _, err := batchChecker(srv).Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{" ", "s1"}); err != nil {
		t.Fatal(err)
	}
	if len(bs.posts) != 1 || len(bs.posts[0]) != 1 || bs.posts[0][0] != "s1" {
		t.Fatalf("posts = %v, want only s1", bs.posts)
	}
}

func TestHoldingsBatchSplitsByCountAndBytes(t *testing.T) {
	t.Parallel()
	var ids []string
	for i := range 4500 {
		ids = append(ids, fmt.Sprintf("s-%05d", i))
	}
	batches := buildHoldingsBatches(ids, 0, 0)
	if len(batches) != 3 || len(batches[0]) != HoldingsBatchSize || len(batches[2]) != 500 {
		t.Fatalf("batch sizes = %d, want 2000/2000/500", len(batches))
	}
	var big []string
	for i := range 2000 {
		big = append(big, fmt.Sprintf("%0250d", i))
	}
	for _, b := range buildHoldingsBatches(big, 0, 0) {
		body, _ := json.Marshal(holdingsBatchRequest{SessionIDs: b})
		if len(body) > holdingsMaxReqBodyBytes {
			t.Fatalf("body %d bytes exceeds %d", len(body), holdingsMaxReqBodyBytes)
		}
	}
	tags := []string{strings.Repeat("<", 250), strings.Repeat("&", 250)}
	for _, b := range buildHoldingsBatches(tags, 1, len(`{"session_ids":[]}`)+1600) {
		body, _ := json.Marshal(holdingsBatchRequest{SessionIDs: b})
		if len(body) > len(`{"session_ids":[]}`)+1600 {
			t.Fatalf("escaped body %d bytes exceeds the cap", len(body))
		}
	}
}

func TestHoldingsBatchSendsLongIDsThroughTheLegacyPath(t *testing.T) {
	t.Parallel()
	long := "held-" + strings.Repeat("x", 300)
	bs := &batchServer{}
	srv := newBatchServer(t, bs)
	held, err := batchChecker(srv).Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"s1", long})
	if err != nil {
		t.Fatal(err)
	}
	if len(bs.posts) != 1 || len(bs.posts[0]) != 1 || bs.gets != 1 || !held.Contains("claude", long) {
		t.Fatalf("posts=%v gets=%d held=%v, want s1 posted and the long ID read via GET", bs.posts, bs.gets, held.Contains("claude", long))
	}
}

func TestHoldingsBatchRejectsWrongProjectOrMissingHoldings(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"wrong_project": `{"holdings":[],"project_id":"other"}`,
		"no_project":    `{"holdings":[]}`,
		"null_holdings": `{"holdings":null,"project_id":"` + platformProject + `"}`,
		"no_holdings":   `{"project_id":"` + platformProject + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			bs := &batchServer{respond: func([]string) string { return body }}
			srv := newBatchServer(t, bs)
			if _, err := batchChecker(srv).Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"s1"}); err == nil {
				t.Fatal("want a fail-closed error")
			}
			if bs.gets != 0 {
				t.Fatal("a malformed 200 must not fall back to GET")
			}
		})
	}
}

func TestHoldingsBatchFallsBackOnlyOnDataHost404(t *testing.T) {
	t.Parallel()
	for _, code := range []int{http.StatusNotFound, http.StatusBadRequest, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusInternalServerError, http.StatusNotImplemented} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			bs := &batchServer{postCode: code}
			srv := newBatchServer(t, bs)
			c := batchChecker(srv)
			held, err := c.Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"held-1", "s2"})
			if code == http.StatusNotFound {
				if err != nil || !held.Contains("claude", "held-1") || bs.gets != 1 {
					t.Fatalf("err=%v gets=%d, want the legacy GET to answer", err, bs.gets)
				}
				if _, err := c.Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"held-2"}); err != nil || len(bs.posts) != 1 {
					t.Fatalf("err=%v posts=%d, want the checker to remember the fallback", err, len(bs.posts))
				}
				return
			}
			if err == nil || bs.gets != 0 {
				t.Fatalf("HTTP %d: err=%v gets=%d, want an error and no fallback", code, err, bs.gets)
			}
		})
	}
}

func TestHoldingsBatchFallbackIsPerChecker(t *testing.T) {
	t.Parallel()
	bs := &batchServer{postCode: http.StatusNotFound}
	srv := newBatchServer(t, bs)
	if _, err := batchChecker(srv).Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	bs.mu.Lock()
	bs.postCode = 0
	bs.mu.Unlock()
	if _, err := batchChecker(srv).Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if len(bs.posts) != 2 {
		t.Fatalf("posts = %d, want a fresh checker to try the batch endpoint again", len(bs.posts))
	}
}

func TestHoldingsAuthHost404NeverFallsBack(t *testing.T) {
	t.Parallel()
	if isHoldingsBatchUnsupported(&api.Error{StatusCode: http.StatusNotFound, FromAuthHost: true}) {
		t.Fatal("an auth-host 404 must not trigger the legacy fallback")
	}
	if !isHoldingsBatchUnsupported(&api.Error{StatusCode: http.StatusNotFound}) {
		t.Fatal("a data-host 404 must trigger the legacy fallback")
	}
	if isHoldingsBatchUnsupported(errors.New("404")) {
		t.Fatal("a non-API error must not trigger the legacy fallback")
	}
}

func TestHoldingsBatchPartialFailureDiscardsEverything(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	bs := &batchServer{}
	bs.respond = func(ids []string) string {
		if n.Add(1) == 2 {
			return `{"holdings":null,"project_id":"` + platformProject + `"}`
		}
		return `{"holdings":[{"source_system":"claude","session_id":"` + ids[0] + `"}],"project_id":"` + platformProject + `"}`
	}
	srv := newBatchServer(t, bs)
	c := batchChecker(srv)
	c.BatchSize = 1
	held, err := c.Check(context.Background(), routing.Project{ProjectID: platformProject}, []string{"a", "b", "c"})
	if err == nil || held.Contains("claude", "a") {
		t.Fatalf("err=%v, want the sibling failure to discard partial holdings", err)
	}
}

func TestHoldingsRetriesCaptivePortalWithoutStrikes(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var rechecks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html>sign in to wifi</html>")
		case 2:
			w.WriteHeader(http.StatusNetworkAuthenticationRequired)
		case 3:
			http.Redirect(w, r, "http://portal.example/login", http.StatusFound)
		case 4:
			blockPage(http.StatusNotFound)(w)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"holdings":[{"source_system":"claude","session_id":"s1"}],"project_id":"p1"}`)
		}
	}))
	defer srv.Close()
	var sleeps []time.Duration
	c := batchChecker(srv)
	c.Sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	c.Recheck = func(context.Context) error {
		rechecks.Add(1)
		return nil
	}
	held, err := c.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"})
	if err != nil || !held.Contains("claude", "s1") {
		t.Fatalf("err=%v, want the portal pages waited out", err)
	}
	if calls.Load() != 5 || len(sleeps) != 4 || sleeps[0] != time.Second || sleeps[2] != 4*time.Second || rechecks.Load() != 4 {
		t.Fatalf("calls=%d sleeps=%v rechecks=%d", calls.Load(), sleeps, rechecks.Load())
	}
}

func TestHoldingsBlockPageLeavesTheProjectRetryable(t *testing.T) {
	t.Parallel()
	for code, want := range map[int]bool{
		http.StatusBadRequest: true, http.StatusUnauthorized: true, http.StatusForbidden: true, http.StatusNotFound: true,
		http.StatusRequestEntityTooLarge: false, http.StatusUnavailableForLegalReasons: true,
	} {
		var gets atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				gets.Add(1)
			}
			blockPage(code)(w)
		}))
		_, err := batchChecker(srv).Check(t.Context(), routing.Project{ProjectID: "p1"}, []string{"s1"})
		srv.Close()
		if err == nil || retryableHoldingsError(err) != want || gets.Load() != 0 {
			t.Errorf("HTTP %d page: err=%v retryable=%v legacy lookups=%d, want retryable=%v and no legacy lookup", code, err, retryableHoldingsError(err), gets.Load(), want)
		}
	}
}

func TestHoldingsOfflineGivesUpAfterTheWaitBudget(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	c := &APIHoldingsChecker{
		ClientFor: func(projectID string) (*api.Client, error) {
			return api.New(&config.Config{APIURL: url, AuthURL: url, APIKey: "sk"}, api.Options{Version: "1", ProjectID: projectID})
		},
		Rand:        func() float64 { return 0 },
		OfflineWait: 40 * time.Second,
	}
	clock := newFakeWireClock()
	c.Now, c.Sleep = clock.Now, clock.Sleep
	if _, err := c.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"}); err == nil {
		t.Fatal("want the network error after the offline budget")
	}
	if total := sumDurations(clock.take()); total != c.OfflineWait {
		t.Fatalf("waited %v, want fast retries then sustained waits up to the 40s budget", total)
	}
}

func TestHoldingsRecheckStopsAfterAThrottleWait(t *testing.T) {
	t.Parallel()
	srv, _, _ := holdingsServer(t, 1, http.StatusTooManyRequests, "5")
	stop := errors.New("policy changed")
	c := &APIHoldingsChecker{ClientFor: historyAPIClient(srv), Rand: func() float64 { return 0 },
		Sleep:   func(context.Context, time.Duration) error { return nil },
		Recheck: func(context.Context) error { return stop },
	}
	if _, err := c.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"}); !errors.Is(err, stop) {
		t.Fatalf("err = %v, want the recheck's error", err)
	}
}

func TestHoldingsShortRetriesOnGatewayErrors(t *testing.T) {
	t.Parallel()
	srv, calls, _ := holdingsServer(t, 2, http.StatusBadGateway, "")
	var sleeps []time.Duration
	c := &APIHoldingsChecker{ClientFor: historyAPIClient(srv), Sleep: func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}}
	if _, err := c.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || len(sleeps) != 2 || sleeps[0] != time.Second || sleeps[1] != 2*time.Second {
		t.Fatalf("calls=%d sleeps=%v", calls.Load(), sleeps)
	}
	srv2, calls2, _ := holdingsServer(t, 100, http.StatusGatewayTimeout, "")
	c.ClientFor = historyAPIClient(srv2)
	if _, err := c.Check(context.Background(), routing.Project{ProjectID: "p1"}, []string{"s1"}); err == nil || calls2.Load() != 4 {
		t.Fatalf("err=%v calls=%d, want 4 attempts then the error", err, calls2.Load())
	}
}
