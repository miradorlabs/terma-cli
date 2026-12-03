package daemon

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func releasedCLIDefault(now time.Time) routing.Team {
	x := activeTeam("e-x", "team-x", personalOrgID, true, now)
	x.Policy.Default, x.Policy.DefaultKnown = false, false
	return x
}

func unconfirmedDefaultRelay(t *testing.T, lookup func(context.Context) (routing.Team, error)) (*projectIngest, *relay.Relay) {
	t.Helper()
	return unconfirmedDefaultRelayWith(t, lookup, sessionLogBytes(t, "s-unlisted", "hello", time.Now().UTC()))
}

func unconfirmedDefaultRelayWith(t *testing.T, lookup func(context.Context) (routing.Team, error), body []byte) (*projectIngest, *relay.Relay) {
	t.Helper()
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
	t.Cleanup(up.Close)
	writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Teams: []routing.Team{releasedCLIDefault(now)}})
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: up.URL, Account: alice}
	d := Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		AgentName:  func(s string) string { return s },
		RefreshTeam: func(_ context.Context, _ *config.Config, _ string, team routing.Team) (routing.Refresh, error) {
			return routing.Refresh{EnrollmentID: team.EnrollmentID, Epoch: team.Epoch, Failure: routing.Transient, At: time.Now().UTC()}, nil
		},
		RepairEvery: 200 * time.Millisecond, RepairDiscover: 50 * time.Millisecond,
		LiveAccount: func(*config.Config) string { return alice },
		DefaultTeam: func(ctx context.Context, _ *config.Config, _ string) (routing.Team, error) { return lookup(ctx) },
	}
	opts := relay.Options{
		Dir: outboxDir, Token: "relay-tok", SignIn: &fakeSignIn{account: alice}, Hold: 1500 * time.Millisecond, TraceHold: 1500 * time.Millisecond,
		Correlators: []shape.Correlator{sessionCorrelator{}},
		Lookup:      func(string, time.Time) (claim.Claim, bool) { return claim.Claim{}, false },
	}
	worker, onRelay := BindTeams(d, cfg, &opts)
	r := relay.New(opts)
	onRelay(r)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { worker(ctx) })
	wg.Go(func() { r.Run(ctx) })
	t.Cleanup(func() { cancel(); wg.Wait() })

	req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer relay-tok")
	req.Header.Set("Content-Type", "application/x-protobuf")
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest = %d", rec.Code)
	}
	return ingest, r
}

func TestAnUnconfirmedDefaultReceivesNothing(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	for name, lookup := range map[string]func(context.Context) (routing.Team, error){
		"discovery pending": func(ctx context.Context) (routing.Team, error) {
			<-ctx.Done()
			return routing.Team{}, ctx.Err()
		},
		"discovery failing": func(context.Context) (routing.Team, error) {
			return routing.Team{}, errors.New("the server is unavailable")
		},
		"discovery without is_default": func(context.Context) (routing.Team, error) {
			return releasedCLIDefault(now), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ingest, r := unconfirmedDefaultRelay(t, lookup)
			time.Sleep(4 * time.Second)
			if got := ingest.seen(); len(got) != 0 {
				t.Fatalf("sent %v (counters %v) while the default was never confirmed by the server", got, r.Stats().Snapshot().Counters)
			}
		})
	}
}

func TestHeldRecordsReachTheRealDefaultOnceTheRepairConfirmsIt(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	release := time.Now().Add(700 * time.Millisecond)
	ingest, r := unconfirmedDefaultRelay(t, func(context.Context) (routing.Team, error) {
		if time.Now().Before(release) {
			return routing.Team{}, errors.New("not yet")
		}
		return fetchedDefault(now), nil
	})
	deadline := time.Now().Add(15 * time.Second)
	for len(ingest.seen()) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := ingest.seen(); len(got) != 1 || got[0] != "team-default" {
		t.Fatalf("delivered %v (counters %v), want the held record in the server's default, team-default", got, r.Stats().Snapshot().Counters)
	}
}

func sessionlessLogBytes(t *testing.T) []byte {
	t.Helper()
	b, err := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  &resourcepb.Resource{},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{TimeUnixNano: uint64(time.Now().UnixNano())}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestASessionlessRecordWaitsForAnUpgradedDefaultToBeConfirmed(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	confirmed := activeTeam("", "team-x", personalOrgID, true, now)
	t.Run("delivered once the repair confirms the same project", func(t *testing.T) {
		t.Parallel()
		release := time.Now().Add(500 * time.Millisecond)
		ingest, r := unconfirmedDefaultRelayWith(t, func(context.Context) (routing.Team, error) {
			if time.Now().Before(release) {
				return routing.Team{}, errors.New("not yet")
			}
			return confirmed, nil
		}, sessionlessLogBytes(t))
		deadline := time.Now().Add(10 * time.Second)
		for len(ingest.seen()) == 0 && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if got := ingest.seen(); len(got) != 1 || got[0] != "team-x" {
			t.Fatalf("delivered %v (counters %v), want the record in team-x once it is confirmed", got, r.Stats().Snapshot().Counters)
		}
	})
	t.Run("dropped when the hold expires first", func(t *testing.T) {
		t.Parallel()
		ingest, r := unconfirmedDefaultRelayWith(t, func(context.Context) (routing.Team, error) {
			return routing.Team{}, errors.New("the server is unavailable")
		}, sessionlessLogBytes(t))
		time.Sleep(4 * time.Second)
		c := r.Stats().Snapshot().Counters
		if got := ingest.seen(); len(got) != 0 || c["dropped.no_session_id.logs"] != 0 || c["held_parts"] == 0 {
			t.Fatalf("delivered %v (counters %v), want the record held, then dropped at expiry", got, c)
		}
		dropped := 0
		for k, v := range c {
			if strings.HasPrefix(k, "dropped.") {
				dropped += v
			}
		}
		if dropped != 1 {
			t.Fatalf("counters %v, want the record dropped once its hold expired", c)
		}
	})
}

func TestARecordAwaitingTheDefaultIsBoundToItsStateAndProject(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	route := func(tm routing.Team, await func(routing.State) string) relay.Routed {
		stateDir, cfgDir := t.TempDir(), t.TempDir()
		setupProfileDir(t, cfgDir, "default", []string{"claude"})
		st := writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Teams: []routing.Team{tm}})
		cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: testOTLPURL, Account: alice}
		return NewTeams(cfg, TeamsDeps{Now: func() time.Time { return now }}).Route(relay.Record{Account: alice, At: now, AwaitDefault: await(st)})
	}
	confirmed := activeTeam("e-x", "team-x", personalOrgID, true, now)
	same := func(st routing.State) string { return st.StateID + "/e-x" }
	if got := route(confirmed, same); got.Outcome != relay.Send || got.Queued.Enrollment != "e-x" {
		t.Fatalf("awaiting the confirmed default = %+v, want it sent", got)
	}
	if got := route(confirmed, func(routing.State) string { return "an-earlier-state/e-x" }); got.Outcome != relay.Drop {
		t.Fatalf("awaiting a default of a replaced state = %+v, want it dropped", got)
	}
	if got := route(confirmed, func(st routing.State) string { return st.StateID + "/e-other" }); got.Outcome != relay.Hold {
		t.Fatalf("awaiting another project of the same state = %+v, want it held", got)
	}
	if got := route(releasedCLIDefault(now), same); got.Outcome != relay.Hold {
		t.Fatalf("awaiting a default not yet confirmed = %+v, want it held", got)
	}
}
