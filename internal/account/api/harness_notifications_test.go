package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestPendingHarnessNotificationsPostsTheSessionAndDecodes(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/harness-notifications/pending" || r.Header.Get("X-Mirador-Project") != "project-123" ||
			r.Header.Get("Authorization") != "Bearer "+liveCredential().AccessToken {
			t.Errorf("%s %s project=%q auth=%q", r.Method, r.URL.Path, r.Header.Get("X-Mirador-Project"), r.Header.Get("Authorization"))
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["harness"] != "agent" || body["session_id"] != "sess-1" || body["since"].(map[string]any)["session_score"] != "2026-12-08T10:00:00Z" {
			t.Errorf("body = %v", body)
		}
		if _, ok := body["since"].(map[string]any)["prompt_insights"]; ok {
			t.Errorf("an unset cursor kind was sent: %v", body)
		}
		_, _ = w.Write([]byte(`{"notifications":[{"id":"run-1","type":"session_score","created_at":"2026-12-08T11:00:00Z","harness":"agent","session_id":"sess-1",
			"session_score":{"run_id":"run-1","score":72,"rubric_version":"r","scored_at":"2026-12-08T11:00:00Z","went_well":"w","do_next":"n","results":[],"previous_score":60.5}}],
			"next_since":{"session_score":"2026-12-08T11:00:00Z"}}`))
	}))
	defer srv.Close()
	client := newTestClient(t, srv.URL, liveCredential(), "project-123")
	resp, err := client.PendingHarnessNotifications(context.Background(), notifications.Request{Harness: "agent", SessionID: "sess-1", Since: &notifications.Cursor{SessionScore: &since}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Notifications) != 1 || resp.Notifications[0].SessionScore.Score != 72 || *resp.Notifications[0].SessionScore.PreviousScore != 60.5 ||
		resp.NextSince.SessionScore == nil || resp.NextSince.PromptInsights != nil {
		t.Errorf("response = %+v", resp)
	}
}

func TestPendingHarnessNotificationsSurfacesRefusals(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusNotFound, http.StatusTooManyRequests, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(status)
		}))
		client := newTestClient(t, srv.URL, liveCredential(), "project-123")
		_, err := client.PendingHarnessNotifications(context.Background(), notifications.Request{Harness: "agent", SessionID: "sess-1"})
		srv.Close()
		apiErr, ok := errors.AsType[*Error](err)
		if !ok || apiErr.StatusCode != status || status == http.StatusTooManyRequests && apiErr.RetryAfter != 7*time.Second {
			t.Errorf("%d: %v", status, err)
		}
	}
}

func TestPendingHarnessNotificationsRefusesAServerKey(t *testing.T) {
	t.Parallel()
	c := &Client{apiKey: "mir_srv_x"}
	if _, err := c.PendingHarnessNotifications(context.Background(), notifications.Request{Harness: "agent", SessionID: "s"}); err == nil {
		t.Fatal("a server key read notifications")
	}
}

func TestCollectionPolicyHarnessNotificationsFlag(t *testing.T) {
	t.Setenv("TERMA_POLICY_STUB", "")
	for _, tt := range []struct {
		name, flag string
		want       bool
	}{
		{"on", `,"harness_notifications":true`, true},
		{"off", `,"harness_notifications":false`, false},
		{"absent", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"policy":{"version":"2.0","terma":{%s,"global":{}%s}},"revision":1,"updated_at":"2026-09-30T12:27:05Z"}`, testCapture, tt.flag)
			}))
			defer srv.Close()
			p, err := newTestClient(t, srv.URL, liveCredential(), "project").CollectionPolicy(context.Background())
			if err != nil || p.HarnessNotifications != tt.want {
				t.Fatalf("policy = %+v, %v; want harness notifications %v", p, err, tt.want)
			}
		})
	}
}
