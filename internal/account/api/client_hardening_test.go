package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestClient_RefusesToFollowRedirects(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, liveCredential(), "project-123")

	err := client.Get(context.Background(), "/v1/traces", nil, &struct{}{})
	if err == nil {
		t.Fatal("expected the redirect to be refused, got nil")
	}
	if !strings.Contains(err.Error(), "redirect") {
		t.Errorf("error = %v, want it to name the refused redirect", err)
	}
}

func TestClient_ConcurrentExpiredRequestsRefreshOnce(t *testing.T) {
	t.Parallel()
	var refreshes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			refreshes.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "mir_cli_rotated",
				"refresh_token": "mir_clr_rotated",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"session_id":    "session-test",
			})
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	expired := &auth.Credential{
		AccessToken:  "mir_cli_stale",
		RefreshToken: "mir_clr_stale",
		ExpiresAt:    time.Now().Add(-time.Hour),
	}
	client := newTestClient(t, srv.URL, expired, "project-123")

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			errs <- client.Get(context.Background(), "/v1/identity", nil, &struct{}{})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent Get failed: %v", err)
		}
	}

	if got := refreshes.Load(); got != 1 {
		t.Errorf("token exchanges = %d, want exactly 1 across %d concurrent requests", got, n)
	}
}

func TestClient_Concurrent401sRefreshOnce(t *testing.T) {
	t.Parallel()
	var refreshes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			refreshes.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "mir_cli_rotated",
				"refresh_token": "mir_clr_rotated",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"session_id":    "session-test",
			})
			return
		}
		if r.Header.Get("Authorization") != "Bearer mir_cli_rotated" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"code":"UNAUTHENTICATED","message":"stale"}}`))
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, liveCredential(), "project-123")

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			errs <- client.Get(context.Background(), "/v1/identity", nil, &struct{}{})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent Get failed: %v", err)
		}
	}

	if got := refreshes.Load(); got != 1 {
		t.Errorf("token exchanges = %d, want exactly 1 despite %d concurrent 401s", got, n)
	}
}

func TestClient_UserAgentPrefixDefaultsToCLI(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var agents []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		agents = append(agents, r.UserAgent())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	for _, prefix := range []string{"", "terma-history/"} {
		c, err := New(&config.Config{APIURL: srv.URL, AuthURL: srv.URL, APIKey: "k"}, Options{Version: "1.2.3", UserAgentPrefix: prefix})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Get(context.Background(), "/v1/ai/sessions", nil, &struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(agents) != 2 || agents[0] != "terma-cli/1.2.3" || agents[1] != "terma-history/1.2.3" {
		t.Fatalf("User-Agents = %v, want [terma-cli/1.2.3 terma-history/1.2.3]", agents)
	}
}
