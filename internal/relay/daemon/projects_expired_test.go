package daemon

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRecordsMadeUnderAnExpiredPolicyWaitOnDiskForTheirAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		diskFails bool
		signedIn  string
		then      func(*routing.Project, time.Time)
		want      int
		left      int
	}{
		"the disk fails at first":             {true, "alice", func(p *routing.Project, now time.Time) { p.Policy.FetchedAt = now }, 1, 0},
		"the policy is read again":            {false, "alice", func(p *routing.Project, now time.Time) { p.Policy.FetchedAt = now }, 1, 0},
		"the policy stays expired":            {false, "alice", func(*routing.Project, time.Time) {}, 0, 1},
		"another account signs in":            {false, "bob", func(p *routing.Project, now time.Time) { p.Policy.FetchedAt = now }, 0, 1},
		"the project turns the account away":  {false, "alice", func(p *routing.Project, now time.Time) { p.Refusals, p.RefusedAt = 2, now }, 0, 0},
		"the policy now withholds everything": {false, "alice", func(p *routing.Project, now time.Time) { p.Policy.FetchedAt, p.Policy.CollectsNothing = now, true }, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			stateDir, cfgDir, outboxDir := t.TempDir(), t.TempDir(), t.TempDir()
			alice := testAccount("alice")
			setupProfileDir(t, cfgDir, "default", []string{"claude"})
			synctest.Test(t, func(t *testing.T) {
				expired := activeProject("e1", "project-1", testOrgA, false, time.Now().Add(-8*24*time.Hour), "github.com/a/r1")
				writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Projects: []routing.Project{expired}})
				cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: testOTLPURL, Account: alice}
				sent := make(chan string, 10)
				start := func(user string) (*relay.Relay, func()) {
					r := relay.New(relay.Options{
						Dir: outboxDir, Token: "relay-tok", SignIn: &fakeSignIn{account: testAccount(user)},
						Router:      NewProjects(cfg, ProjectsDeps{AgentName: func(s string) string { return s }}),
						Correlators: []shape.Correlator{sessionCorrelator{}},
						HTTP: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
							body, _ := io.ReadAll(r.Body)
							sent <- r.Header.Get("Authorization") + " " + string(body)
							return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
						})},
						Lookup: func(string, time.Time) (claim.Claim, bool) {
							return claim.Claim{Profile: "default", Account: alice, Kind: claim.KindRepository, Tool: "claude", Repository: config.Repository{Origin: "github.com/a/r1"}}, true
						},
					})
					ctx, cancel := context.WithCancel(t.Context())
					done := make(chan struct{})
					go func() { defer close(done); r.Run(ctx) }()
					return r, func() { cancel(); <-done }
				}

				blocker := filepath.Join(outboxDir, ".projects")
				if tc.diskFails {
					if err := os.WriteFile(blocker, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				r, stop := start("alice")
				req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(sessionLogBytes(t, "s1", "SECRET-PROMPT", time.Now())))
				req.Header.Set("Authorization", "Bearer relay-tok")
				req.Header.Set("Content-Type", "application/x-protobuf")
				rec := httptest.NewRecorder()
				r.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("ingest = %d", rec.Code)
				}
				time.Sleep(2 * time.Second)
				if tc.diskFails {
					if err := os.Remove(blocker); err != nil {
						t.Fatal(err)
					}
					time.Sleep(2 * time.Second)
				}
				if queued := queuedProjectFiles(t, outboxDir); len(queued) != 1 {
					t.Errorf("%d queued while the relay runs, want the record on disk before it stops", len(queued))
				}
				time.Sleep(time.Hour)
				stop()
				if queued := queuedProjectFiles(t, outboxDir); len(queued) != 1 || len(sent) != 0 {
					t.Fatalf("after an hour under an expired policy: %d queued, %d sent; want the record kept on disk and unsent", len(queued), len(sent))
				}

				if _, err := routing.Update(stateDir, "default", routing.Expect{Account: alice}, func(s *routing.State) error {
					tc.then(&s.Projects[0], time.Now())
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				_, stop = start(tc.signedIn)
				time.Sleep(5 * time.Minute)
				stop()
				if len(sent) != tc.want || len(queuedProjectFiles(t, outboxDir)) != tc.left {
					t.Fatalf("%d sent and %d queued, want %d and %d", len(sent), len(queuedProjectFiles(t, outboxDir)), tc.want, tc.left)
				}
				for range len(sent) {
					if got := <-sent; !strings.HasPrefix(got, "Bearer tok-"+alice+" ") {
						t.Fatalf("sent as %q, want alice's own token", strings.Fields(got)[:2])
					}
				}
				losses, err := relay.ReadOutboxLosses(outboxDir)
				if err != nil || len(losses.Counts) != 0 {
					t.Fatalf("losses %+v (%v), want none", losses, err)
				}
			})
		})
	}
}
