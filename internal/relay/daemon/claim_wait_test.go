package daemon

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestAnUnplacedRecordWaitsForItsClaimWhenItCanStillBeCorrelated(t *testing.T) {
	t.Parallel()
	stateDir, cfgDir := t.TempDir(), t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})
	repo := activeTeam("e-repo", "team-repo", testOrgA, false, now, "github.com/a/r1")
	def := activeTeam("e-default", "team-default", testOrgA, true, now)
	writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Teams: []routing.Team{repo, def}})
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: testOTLPURL, Account: alice}
	teams := NewTeams(cfg, TeamsDeps{Now: func() time.Time { return now }})

	for _, tc := range []struct {
		name string
		rec  relay.Record
		want relay.Outcome
	}{
		{"keyed by session", relay.Record{Session: "s1", Account: alice, Keyed: true, At: now}, relay.Hold},
		{"keyed by trace ID or PID", relay.Record{Account: alice, Keyed: true, At: now}, relay.Hold},
		{"no correlation key", relay.Record{Account: alice, At: now}, relay.Send},
	} {
		got := teams.Route(tc.rec)
		if got.Outcome != tc.want || got.Queued.Enrollment != "e-default" {
			t.Errorf("%s: Route = %+v, want outcome %v for the default project", tc.name, got, tc.want)
		}
	}
}

func TestAnEarlyTraceSpanFollowsItsSessionToTheRepositoryProject(t *testing.T) {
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
		Dir: outboxDir, Token: "relay-tok", SignIn: &fakeSignIn{account: alice}, Hold: 5 * time.Second,
		Correlators: []shape.Correlator{sessionCorrelator{}},
		Lookup: func(session string, _ time.Time) (claim.Claim, bool) {
			if session != "s-trace" {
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

	traceID := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	post := func(body []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer relay-tok")
		req.Header.Set("Content-Type", "application/x-protobuf")
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("ingest = %d", rec.Code)
		}
	}
	post(spanBytes(t, traceID, "", "early", now))
	time.Sleep(time.Second)
	if got := ingest.seen(); len(got) != 0 {
		t.Fatalf("sent %v before the span's session was known", got)
	}
	post(spanBytes(t, traceID, "s-trace", "session_loop", now))

	deadline := time.Now().Add(10 * time.Second)
	for len(ingest.seen()) < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	got := ingest.seen()
	if len(got) == 0 {
		t.Fatalf("nothing delivered (counters %v)", r.Stats().Snapshot().Counters)
	}
	for _, p := range got {
		if p != "team-repo" {
			t.Fatalf("delivered to %v (counters %v), want both spans in team-repo", got, r.Stats().Snapshot().Counters)
		}
	}
	if n := r.Stats().Snapshot().Counters["forwarded.traces"]; n != 2 {
		t.Fatalf("forwarded %d spans (counters %v), want 2", n, r.Stats().Snapshot().Counters)
	}
}

func spanBytes(t *testing.T, traceID []byte, session, name string, at time.Time) []byte {
	t.Helper()
	var attrs []*commonpb.KeyValue
	if session != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "session.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: session}}})
	}
	b, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: traceID, SpanId: []byte{byte(len(name)), 2, 3, 4, 5, 6, 7, 8}, Name: name, Attributes: attrs,
			StartTimeUnixNano: uint64(at.UnixNano()), EndTimeUnixNano: uint64(at.Add(time.Second).UnixNano()),
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
