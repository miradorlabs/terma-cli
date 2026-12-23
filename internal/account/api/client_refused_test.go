package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

type refusingServer struct {
	client    *Client
	refresh   http.HandlerFunc
	onRefusal func()
	sent      []string
	refreshes int
}

func startRefusingServer(t *testing.T) *refusingServer {
	t.Helper()
	s := &refusingServer{onRefusal: func() {}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			s.refreshes++
			s.refresh(w, r)
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.sent = append(s.sent, token)
		if token == "access-0" {
			s.onRefusal()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	s.client = startProcess(t, signedInDir(t, freshPair()), &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}})
	return s
}

func TestARequestDoesNotResendATokenItWasRefused(t *testing.T) {
	s := startRefusingServer(t)
	s.refresh = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "420")
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	for range 3 {
		if err := s.client.Get(t.Context(), "/v1/anything", nil, nil); !RenewalRetryable(err) || errors.Is(err, auth.ErrNotLoggedIn) {
			t.Fatalf("Get = %v, want an error worth retrying that keeps the sign-in", err)
		}
	}
	if !slices.Equal(s.sent, []string{"access-0"}) || s.refreshes != 1 {
		t.Fatalf("sent %v with %d refreshes, want the refused token sent once and one refresh", s.sent, s.refreshes)
	}
	peer := storedPair(t, s.client)
	peer.AccessToken, peer.RefreshToken, peer.RefreshInDoubtSince = "access-peer", "refresh-peer", time.Time{}
	if err := auth.UpdateCredential(s.client.dir, config.DefaultProfile, peer); err != nil {
		t.Fatal(err)
	}
	if err := s.client.Get(t.Context(), "/v1/anything", nil, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.sent, []string{"access-0", "access-peer"}) || s.refreshes != 1 {
		t.Fatalf("sent %v with %d refreshes, want another process's replacement used without a refresh", s.sent, s.refreshes)
	}
}

func TestALateRefusalOfAnOldTokenDoesNotCondemnItsReplacement(t *testing.T) {
	s := startRefusingServer(t)
	s.refresh = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":3600,"session_id":"session-test","user":{"id":"user-1"}}`)
	}
	s.onRefusal = func() {
		if err := s.client.RefreshRefused(t.Context(), TokenSHA256("access-0")); err != nil {
			t.Errorf("RefreshRefused: %v", err)
		}
	}
	for range 2 {
		if err := s.client.Get(t.Context(), "/v1/anything", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(s.sent, []string{"access-0", "access-1", "access-1"}) || s.refreshes != 1 {
		t.Fatalf("sent %v with %d refreshes, want the replacement used after one refresh", s.sent, s.refreshes)
	}
}

func TestALateRefusalOfAnOldTokenKeepsTheCurrentOneRefused(t *testing.T) {
	s := startRefusingServer(t)
	s.refresh = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "420")
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	requireUnavailable(t, s.client.Get(t.Context(), "/v1/anything", nil, nil))
	requireUnavailable(t, s.client.RefreshRefused(t.Context(), TokenSHA256("access-older")))
	requireUnavailable(t, s.client.Get(t.Context(), "/v1/anything", nil, nil))
	if !slices.Equal(s.sent, []string{"access-0"}) || s.refreshes != 1 {
		t.Fatalf("sent %v with %d refreshes, want the refused token sent once", s.sent, s.refreshes)
	}
}
