package history

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/httpconn"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestHoldingsWaitsForAReplacementOfARefusedToken(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{
		"refresh answers a bare 401": http.StatusUnauthorized,
		"refresh is throttled":       http.StatusTooManyRequests,
		"refresh is unavailable":     http.StatusServiceUnavailable,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if r.URL.Path != aiSessionsHoldingsPath {
					w.Header().Set("Retry-After", "420")
					w.WriteHeader(status)
					return
				}
				token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				mu.Lock()
				sent = append(sent, token)
				mu.Unlock()
				if token != "renewed" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"project_id":"p1","holdings":[{"source_system":"claude","session_id":"s1"}]}`)
			}))
			t.Cleanup(srv.Close)
			dir := t.TempDir()
			if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
				t.Fatal(err)
			}
			cred := &auth.Credential{AccessToken: "original", RefreshToken: "refresh-0", SessionID: "session-test", UserID: "user-1", AuthURL: srv.URL, ExpiresAt: time.Now().Add(time.Hour)}
			if _, err := auth.SaveCredential(dir, config.DefaultProfile, cred); err != nil {
				t.Fatal(err)
			}
			waits := 0
			checker := &APIHoldingsChecker{
				Rand: func() float64 { return 0 },
				ClientFor: func(string) (*api.Client, error) {
					return api.New(&config.Config{Dir: dir, ProfileName: config.DefaultProfile, APIURL: srv.URL, AuthURL: srv.URL}, api.Options{Version: "9.9.9"})
				},
				Sleep: func(context.Context, time.Duration) error {
					if waits++; waits != 2 {
						return nil
					}
					peer := *cred
					peer.AccessToken, peer.RefreshToken = "renewed", "refresh-1"
					return auth.UpdateCredential(dir, config.DefaultProfile, &peer)
				},
			}
			held, err := checker.Check(t.Context(), routing.Project{ProjectID: "p1"}, []string{"s1"})
			if err != nil || !held.Contains("claude", "s1") {
				t.Fatalf("Check = %v, %v; want s1 held", held, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, []string{"original", "renewed"}) || waits != 2 {
				t.Fatalf("sent %v after %d waits, want the refused token sent once and the replacement after 2 waits", sent, waits)
			}
		})
	}
}

type asleepWhileConnecting struct {
	asleep    time.Duration
	sent      []string
	refreshes int
}

func (a *asleepWhileConnecting) RoundTrip(r *http.Request) (*http.Response, error) {
	answer := httptest.NewRecorder()
	answer.Header().Set("Content-Type", "application/json")
	if r.URL.Path == aiSessionsHoldingsPath {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		a.sent = append(a.sent, token)
		if token == "original" {
			answer.WriteHeader(http.StatusUnauthorized)
		}
		_, _ = io.WriteString(answer, `{"project_id":"p1","holdings":[{"source_system":"claude","session_id":"s1"}]}`)
	} else {
		httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
		time.Sleep(a.asleep)
		a.asleep = 0
		if _, err := io.ReadAll(r.Body); err != nil {
			return nil, err
		}
		a.refreshes++
		_, _ = io.WriteString(answer, `{"access_token":"renewed","refresh_token":"refresh-1","expires_in":3600,"session_id":"session-test","user":{"id":"user-1"}}`)
	}
	resp := answer.Result()
	resp.Request = r
	return resp, nil
}

func TestHoldingsSurvivesASleepWhileTheRefreshConnects(t *testing.T) {
	for name, retryAfterSleep := range map[string]func(*testing.T, *api.Client){
		"holdings check": func(t *testing.T, client *api.Client) {
			checker := &APIHoldingsChecker{Rand: func() float64 { return 0 }, ClientFor: func(string) (*api.Client, error) { return client, nil }}
			held, err := checker.Check(t.Context(), routing.Project{ProjectID: "p1"}, []string{"s1"})
			if err != nil || !held.Contains("claude", "s1") {
				t.Fatalf("Check = %v, %v; want s1 held", held, err)
			}
		},
		"upload": func(t *testing.T, client *api.Client) {
			err := client.RefreshRefused(t.Context(), api.TokenSHA256("original"))
			if !credentialRetryable(err) {
				t.Fatalf("refresh = %v, want the upload to wait and retry", err)
			}
			if err := client.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport := &asleepWhileConnecting{asleep: 2 * time.Minute}
				original := httpconn.Shared
				httpconn.Shared = transport
				defer func() { httpconn.Shared = original }()
				dir, authURL := t.TempDir(), "http://auth.test"
				if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
					t.Fatal(err)
				}
				cred := &auth.Credential{AccessToken: "original", RefreshToken: "refresh-0", SessionID: "session-test", UserID: "user-1", AuthURL: authURL, ExpiresAt: time.Now().Add(time.Hour)}
				if _, err := auth.SaveCredential(dir, config.DefaultProfile, cred); err != nil {
					t.Fatal(err)
				}
				client, err := api.New(&config.Config{Dir: dir, ProfileName: config.DefaultProfile, APIURL: authURL, AuthURL: authURL}, api.Options{Version: "9.9.9"})
				if err != nil {
					t.Fatal(err)
				}
				retryAfterSleep(t, client)
				if client.Credential().AccessToken != "renewed" || transport.refreshes != 1 || slices.Contains(transport.sent[min(1, len(transport.sent)):], "original") {
					t.Fatalf("sent %v with %d refreshes, want the refused token sent at most once and one refresh", transport.sent, transport.refreshes)
				}
			})
		})
	}
}
