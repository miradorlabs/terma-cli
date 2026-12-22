//go:build unix

package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestARefreshThatNeverConnectedSurvivesAStoreThatCannotBeWritten(t *testing.T) {
	shortRetries(t, 150*time.Millisecond, 10*time.Millisecond)
	shortGrace(t, 150*time.Millisecond)
	script := &refreshScript{}
	srv := httptest.NewServer(http.HandlerFunc(script.serve))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL, &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0",
		ExpiresAt: time.Now().Add(-time.Hour), UserID: "user-1"}, "")
	t.Cleanup(func() { _ = os.Chmod(c.dir, 0o700) })
	var dials atomic.Int32
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		dials.Add(1)
		if err := os.Chmod(c.dir, 0o500); err != nil {
			t.Error(err)
		}
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	})
	if err := c.Refresh(context.Background()); err == nil || errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("Refresh = %v, want a plain error", err)
	}
	if dials.Load() != 1 {
		t.Fatalf("%d dials, want 1", dials.Load())
	}
	if err := os.Chmod(c.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	other := newTestClientInDir(t, c.dir, srv.URL)
	if err := other.Refresh(context.Background()); err != nil {
		t.Fatalf("a later refresh = %v, want the unspent sign-in renewed", err)
	}
	stored, err := auth.LoadCredential(c.dir, config.DefaultProfile)
	if err != nil || stored.RefreshToken != "refresh-1" || !stored.RefreshInDoubtSince.IsZero() {
		t.Fatalf("stored %+v, %v; want the renewed pair with no doubt", stored, err)
	}
	if sent := script.sent(); len(sent) != 1 || sent[0] != "refresh-0" {
		t.Fatalf("presented %v, want refresh-0 once", sent)
	}
}

func TestAClearTheStoreRefusesIsReported(t *testing.T) {
	script := &refreshScript{answers: []string{"429"}}
	srv := httptest.NewServer(http.HandlerFunc(script.serve))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL, &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0",
		ExpiresAt: time.Now().Add(-time.Hour), UserID: "user-1"}, "")
	t.Cleanup(func() { _ = os.Chmod(c.dir, 0o700) })
	script.onAnswer = func(int) {
		if err := os.Chmod(c.dir, 0o500); err != nil {
			t.Error(err)
		}
	}
	err := c.Refresh(context.Background())
	if apiErr, ok := errors.AsType[*Error](err); !ok || apiErr.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("Refresh = %v, want the 429 kept", err)
	}
	if !strings.Contains(err.Error(), "clear the in-doubt record of this refresh") {
		t.Fatalf("Refresh = %v, want the failed clear reported", err)
	}
}

func TestARefreshWhoseBodyNeverLeftIsNotInDoubt(t *testing.T) {
	shortRetries(t, 150*time.Millisecond, 10*time.Millisecond)
	script := &refreshScript{}
	srv := httptest.NewServer(http.HandlerFunc(script.serve))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL, &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0",
		ExpiresAt: time.Now().Add(-time.Hour), UserID: "user-1"}, "")
	var attempts atomic.Int32
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts.Add(1)
		if trace := httptrace.ContextClientTrace(r.Context()); trace != nil && trace.GotConn != nil {
			trace.GotConn(httptrace.GotConnInfo{Reused: true, WasIdle: true})
		}
		return nil, errors.New("tls: handshake failure on the redial of a closed idle connection")
	})
	err := c.Refresh(context.Background())
	if err == nil || errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("Refresh = %v, want a plain error", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Fatalf("%d attempts, want 1: a refresh whose body never left is not in doubt", n)
	}
	if got := storedPair(t, c); got.RefreshToken != "refresh-0" || !got.RefreshInDoubtSince.IsZero() {
		t.Fatalf("stored %+v, want the pair kept with no doubt", got)
	}
}
