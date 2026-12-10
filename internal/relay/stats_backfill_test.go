package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStatsCarryHistoryBackfillOnlyWhenThereIsOne(t *testing.T) {
	var backfill atomic.Pointer[HistoryBackfillStats]
	r := New(Options{Token: "tok", HistoryBackfill: func() *HistoryBackfillStats { return backfill.Load() }})
	get := func() map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/stats", nil)
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/stats = %d", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	if _, ok := get()["history_backfill"]; ok {
		t.Fatal("/stats names a history backfill when there is none")
	}
	backfill.Store(&HistoryBackfillStats{Profile: "default", State: "paused_auth", SessionsDone: 3})
	got, ok := get()["history_backfill"].(map[string]any)
	if !ok || got["state"] != "paused_auth" || got["sessions_done"] != float64(3) {
		t.Fatalf("history_backfill = %v", got)
	}
	snap, err := json.Marshal(r.Stats().Snapshot())
	if err != nil || !strings.Contains(string(snap), `"history_backfill":{"profile":"default","state":"paused_auth"`) {
		t.Fatalf("shutdown snapshot = %s (%v)", snap, err)
	}
}

func TestHistoryNudgeNeedsTheTokenAndPost(t *testing.T) {
	var nudges atomic.Int32
	r := New(Options{Token: "tok", HistoryNudge: func() { nudges.Add(1) }})
	for _, c := range []struct {
		method, auth string
		want         int
	}{
		{http.MethodPost, "", http.StatusUnauthorized},
		{http.MethodGet, "Bearer tok", http.StatusMethodNotAllowed},
		{http.MethodPost, "Bearer tok", http.StatusOK},
	} {
		req := httptest.NewRequest(c.method, "/history/nudge", nil)
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s %q = %d, want %d", c.method, c.auth, rec.Code, c.want)
		}
	}
	if nudges.Load() != 1 {
		t.Fatalf("nudges = %d, want 1", nudges.Load())
	}
}
