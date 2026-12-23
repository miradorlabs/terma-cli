package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
)

func TestHistoryWaitsForAReplacementOfARefusedToken(t *testing.T) {
	for name, answer := range map[string]struct {
		status     int
		retryAfter string
	}{
		"auth host unavailable":                {http.StatusServiceUnavailable, "420"},
		"auth host throttling":                 {http.StatusTooManyRequests, "420"},
		"auth host throttling without a delay": {http.StatusTooManyRequests, ""},
		"a proxy's 401":                        {http.StatusUnauthorized, "420"},
		"a proxy's 401 without a delay":        {http.StatusUnauthorized, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAuth(t)
			authSandbox(t, f)
			f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", answer.retryAfter)
				w.WriteHeader(answer.status)
			})
			stored := storedSession(f)
			if err := saveSignIn(testApp.dir, stored); err != nil {
				t.Fatal(err)
			}
			cfg, err := testApp.loadConfig()
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var sent []string
			ingest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				sent = append(sent, r.Header.Get("Authorization"))
				if len(sent) == 1 {
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			defer ingest.Close()
			waits := 0
			tr := &history.Transport{Version: "test", HTTP: ingest.Client(), SignIn: testApp.signInSource(cfg),
				Sleep: func(context.Context, time.Duration) error {
					if waits++; waits < 3 {
						return nil
					}
					mu.Lock()
					defer mu.Unlock()
					if len(sent) != 1 {
						t.Errorf("%d uploads while no replacement was available, want 1", len(sent))
					}
					renewed := *stored
					renewed.AccessToken, renewed.RefreshToken = "renewed", refreshTokenPrefix+"renewed"
					return auth.UpdateCredential(testApp.dir, config.DefaultProfile, &renewed)
				}}
			err = tr.NewRoutePacer().Send(t.Context(), history.SendRequest{Endpoint: ingest.URL, ProjectID: "project-a",
				Account: auth.AccountKey(f.srv.URL, "u-1"), Body: []byte("payload"), FailOnSignInLost: true})
			if err != nil {
				t.Fatalf("Send = %v, want the upload resumed", err)
			}
			if want := []string{"Bearer " + stored.AccessToken, "Bearer renewed"}; !slices.Equal(sent, want) || waits != 3 {
				t.Fatalf("sent %q after %d waits, want %q after 3", sent, waits, want)
			}
		})
	}
}
