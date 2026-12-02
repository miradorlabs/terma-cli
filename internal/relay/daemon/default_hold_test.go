package daemon

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type projectIngest struct {
	mu       sync.Mutex
	projects []string
}

func (p *projectIngest) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.projects...)
}

func TestUnplacedAndOutsideGitRecordsWaitForTheDefaultProjectAndAreSent(t *testing.T) {
	t.Parallel()
	expired := func(tm *routing.Team) { tm.Policy.FetchedAt = time.Now().UTC().Add(-config.MaxPolicyAge - time.Hour) }
	refused := func(tm *routing.Team) { tm.Refusals, tm.LastError = 2, routing.Terminal }
	for _, tc := range []struct {
		name  string
		block func(*routing.Team)
		hold  time.Duration
	}{
		{"expired", expired, 2 * time.Second},
		{"refused", refused, 2 * time.Second},
		{"expired, pinned once its hold ends", expired, 500 * time.Millisecond},
		{"refused, pinned once its hold ends", refused, 500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateDir, cfgDir, outboxDir := t.TempDir(), t.TempDir(), t.TempDir()
			now := time.Now().UTC().Truncate(time.Second)
			alice := testAccount("alice")
			setupProfileDir(t, cfgDir, "default", []string{"claude"})

			ingest := &projectIngest{}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ingest.mu.Lock()
				ingest.projects = append(ingest.projects, r.Header.Get("X-Mirador-Project"))
				ingest.mu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			defer up.Close()

			repo := activeTeam("e-repo", "team-repo", testOrgA, false, now, "github.com/a/r1")
			def := activeTeam("e-default", "team-default", testOrgA, true, now)
			tc.block(&def)
			writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Teams: []routing.Team{repo, def}})
			cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: up.URL, Account: alice}

			d := Deps{
				LoadConfig: func() (*config.Config, error) { return cfg, nil },
				AgentName:  func(s string) string { return s },
				RefreshTeam: func(_ context.Context, _ *config.Config, _ string, team routing.Team) (routing.Refresh, error) {
					return routing.Refresh{EnrollmentID: team.EnrollmentID, Epoch: team.Epoch, Failure: routing.Transient, At: time.Now().UTC()}, nil
				},
			}
			opts := relay.Options{
				Dir: outboxDir, Token: "relay-tok", SignIn: &fakeSignIn{account: alice}, Hold: tc.hold,
				Correlators: []shape.Correlator{sessionCorrelator{}},
				Lookup: func(session string, _ time.Time) (claim.Claim, bool) {
					if session != "s-outside" {
						return claim.Claim{}, false
					}
					return claim.Claim{Profile: "default", Account: alice, Kind: claim.KindOutsideGit, Tool: "claude"}, true
				},
			}
			worker, onRelay := BindTeams(d, cfg, &opts)
			r := relay.New(opts)
			onRelay(r)
			ctx, cancel := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			wg.Go(func() { worker(ctx) })
			wg.Go(func() { r.Run(ctx) })
			defer func() { cancel(); wg.Wait() }()

			for _, session := range []string{"s-unplaced", "s-outside"} {
				req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(sessionLogBytes(t, session, "hello", now)))
				req.Header.Set("Authorization", "Bearer relay-tok")
				req.Header.Set("Content-Type", "application/x-protobuf")
				rec := httptest.NewRecorder()
				r.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("ingest %s = %d", session, rec.Code)
				}
			}

			time.Sleep(2500 * time.Millisecond)
			if got := ingest.seen(); len(got) != 0 {
				t.Fatalf("sent %v while the default project could not send", got)
			}
			for k, v := range r.Stats().Snapshot().Counters {
				if v > 0 && len(k) > 8 && k[:8] == "dropped." {
					t.Fatalf("dropped while the default project could not send: %s=%d (%v)", k, v, r.Stats().Snapshot().Counters)
				}
			}

			if _, err := routing.Update(stateDir, "default", routing.Expect{Account: alice}, func(s *routing.State) error {
				tm := &s.Teams[len(s.Teams)-1]
				tm.Policy.FetchedAt, tm.Refusals, tm.LastError = time.Now().UTC(), 0, ""
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for len(ingest.seen()) < 2 && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
			got := ingest.seen()
			if len(got) < 2 {
				t.Fatalf("delivered %v after the default project recovered (counters %v), want both records", got, r.Stats().Snapshot().Counters)
			}
			for _, p := range got {
				if p != "team-default" {
					t.Fatalf("delivered to %q, want only the default project: %v", p, got)
				}
			}
		})
	}
}

func TestAnUnplacedRecordStillFollowsALateClaimWhileTheDefaultIsBlocked(t *testing.T) {
	t.Parallel()
	for _, blocked := range []bool{true, false} {
		t.Run(map[bool]string{true: "blocked default", false: "active default"}[blocked], func(t *testing.T) {
			t.Parallel()
			lateClaim(t, blocked)
		})
	}
}

func lateClaim(t *testing.T, blocked bool) {
	stateDir, cfgDir, outboxDir := t.TempDir(), t.TempDir(), t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})

	ingest := &projectIngest{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ingest.mu.Lock()
		ingest.projects = append(ingest.projects, r.Header.Get("X-Mirador-Project"))
		ingest.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	repo := activeTeam("e-repo", "team-repo", testOrgA, false, now, "github.com/a/r1")
	def := activeTeam("e-default", "team-default", testOrgA, true, now)
	def.SignInNeeded = blocked
	writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Teams: []routing.Team{repo, def}})
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: up.URL, Account: alice}

	var mu sync.Mutex
	claimed := false
	d := Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		AgentName:  func(s string) string { return s },
		RefreshTeam: func(_ context.Context, _ *config.Config, _ string, team routing.Team) (routing.Refresh, error) {
			return routing.Refresh{EnrollmentID: team.EnrollmentID, Epoch: team.Epoch, Failure: routing.Transient, At: time.Now().UTC()}, nil
		},
	}
	opts := relay.Options{
		Dir: outboxDir, Token: "relay-tok", SignIn: &fakeSignIn{account: alice},
		Correlators: []shape.Correlator{sessionCorrelator{}},
		Lookup: func(session string, _ time.Time) (claim.Claim, bool) {
			mu.Lock()
			defer mu.Unlock()
			if session != "s-late" || !claimed {
				return claim.Claim{}, false
			}
			return claim.Claim{Profile: "default", Account: alice, Kind: claim.KindRepository, Tool: "claude", Repository: config.Repository{Origin: "github.com/a/r1"}}, true
		},
	}
	worker, onRelay := BindTeams(d, cfg, &opts)
	r := relay.New(opts)
	onRelay(r)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { worker(ctx) })
	wg.Go(func() { r.Run(ctx) })
	defer func() { cancel(); wg.Wait() }()

	req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(sessionLogBytes(t, "s-late", "hello", now)))
	req.Header.Set("Authorization", "Bearer relay-tok")
	req.Header.Set("Content-Type", "application/x-protobuf")
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest = %d", rec.Code)
	}
	time.Sleep(1500 * time.Millisecond)
	mu.Lock()
	claimed = true
	mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for len(ingest.seen()) < 1 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := ingest.seen(); len(got) != 1 || got[0] != "team-repo" {
		t.Fatalf("delivered %v (counters %v), want the record placed by its late claim in team-repo", got, r.Stats().Snapshot().Counters)
	}
}
