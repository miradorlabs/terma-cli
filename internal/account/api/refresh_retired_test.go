package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestASignInRetiredAfterAnotherProcessRotatedItIsNeverPresented(t *testing.T) {
	script := &refreshScript{}
	var mu sync.Mutex
	var bearers []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != tokenPath {
			mu.Lock()
			bearers = append(bearers, r.Header.Get("Authorization"))
			mu.Unlock()
		}
		script.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	held := newTestClient(t, srv.URL, &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0",
		ExpiresAt: time.Now().Add(-time.Hour), UserID: "user-1"}, "")
	if err := newTestClientInDir(t, held.dir, srv.URL).Refresh(context.Background()); err != nil {
		t.Fatalf("the other process's refresh: %v", err)
	}
	if got := storedPair(t, held); got.AccessToken != "access-1" || got.Expired() {
		t.Fatalf("stored %+v, want the other process's fresh access-1", got)
	}
	second := newTestClientInDir(t, held.dir, srv.URL)
	if err := auth.MarkRetired(held.dir, config.DefaultProfile, "session-test"); err != nil {
		t.Fatal(err)
	}

	waiting := held.currentGen()
	if err := held.Refresh(context.Background()); !errors.Is(err, auth.ErrSignInRetired) {
		t.Errorf("Refresh = %v, want the stored retirement honoured", err)
	}
	if err := held.Refresh(context.Background()); !errors.Is(err, auth.ErrSignInRetired) {
		t.Errorf("a second Refresh = %v, want the stored retirement honoured", err)
	}
	expired := func(_, current *auth.Credential) bool { return current.Expired() }
	if err := held.refreshIfCurrent(context.Background(), waiting, expired); !errors.Is(err, auth.ErrSignInRetired) {
		t.Errorf("a refresh that waited behind the first = %v, want the stored retirement honoured", err)
	}
	if held.Credential().RetiredAt.IsZero() {
		t.Error("the client does not hold the sign-in retired")
	}
	if err := second.Get(context.Background(), "/v1/identity", nil, &struct{}{}); !errors.Is(err, auth.ErrSignInRetired) {
		t.Errorf("Get = %v, want the stored retirement honoured", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bearers) != 0 {
		t.Fatalf("the retired sign-in was presented as %v", bearers)
	}
	if sent := script.sent(); len(sent) != 1 {
		t.Fatalf("presented %v, want only the other process's refresh", sent)
	}
}

func TestARefreshThatWaitedBehindARetiredAnswerIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"code":"UNAUTHENTICATED","reason":"SIGN_IN_RETIRED","message":"retired"}}`))
	}))
	t.Cleanup(srv.Close)
	held := newTestClient(t, srv.URL, &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0",
		ExpiresAt: time.Now().Add(-time.Hour), UserID: "user-1"}, "")
	if err := auth.UpdateCredential(held.dir, config.DefaultProfile, &auth.Credential{AccessToken: "access-x", RefreshToken: "refresh-x",
		ExpiresAt: time.Now().Add(-time.Minute), SessionID: "session-test", AuthURL: srv.URL, UserID: "user-1"}); err != nil {
		t.Fatal(err)
	}
	waiting := held.currentGen()
	if err := held.Refresh(context.Background()); !errors.Is(err, auth.ErrSignInRetired) {
		t.Fatalf("Refresh = %v, want the retired answer", err)
	}
	expired := func(_, current *auth.Credential) bool { return current.Expired() }
	if err := held.refreshIfCurrent(context.Background(), waiting, expired); !errors.Is(err, auth.ErrSignInRetired) {
		t.Fatalf("a refresh that waited behind the first = %v, want retired", err)
	}
}

func newTestClientInDir(t *testing.T, dir, url string) *Client {
	t.Helper()
	c, err := New(&config.Config{Dir: dir, ProfileName: config.DefaultProfile, APIURL: url, AuthURL: url}, Options{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	c.replace(&auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0", ExpiresAt: time.Now().Add(-time.Hour),
		SessionID: "session-test", AuthURL: url, UserID: "user-1"})
	return c
}
