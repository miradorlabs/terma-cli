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
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestEveryUnplacedRecordWaitsForItsClaimWhenOtherProjectsAreSelected(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	for _, tc := range []struct {
		name  string
		teams []routing.Team
		want  relay.Outcome
	}{
		{"a repository project and the default", []routing.Team{activeTeam("e-repo", "team-repo", testOrgA, false, now, "github.com/a/r1"), activeTeam("e-default", "team-default", testOrgA, true, now)}, relay.Hold},
		{"only the default", []routing.Team{activeTeam("e-default", "team-default", testOrgA, true, now)}, relay.Send},
	} {
		stateDir, cfgDir := t.TempDir(), t.TempDir()
		setupProfileDir(t, cfgDir, "default", []string{"claude"})
		writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Teams: tc.teams})
		cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: testOTLPURL, Account: alice}
		teams := NewTeams(cfg, TeamsDeps{Now: func() time.Time { return now }})
		for _, rec := range []relay.Record{{Session: "s1", Account: alice, At: now}, {Account: alice, At: now}} {
			got := teams.Route(rec)
			if got.Outcome != tc.want || got.Queued.Enrollment != "e-default" {
				t.Errorf("%s, session %q: Route = %+v, want outcome %v for the default project", tc.name, rec.Session, got, tc.want)
			}
		}
	}
}

type claimRig struct {
	t      *testing.T
	r      *relay.Relay
	ingest *projectIngest
}

func newClaimRig(t *testing.T, hold time.Duration) *claimRig {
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
		Dir: outboxDir, Token: "relay-tok", SignIn: &fakeSignIn{account: alice}, Hold: hold, TraceHold: hold,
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
	t.Cleanup(func() { cancel(); wg.Wait() })
	return &claimRig{t: t, r: r, ingest: ingest}
}

func (c *claimRig) post(path string, body []byte) {
	c.t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer relay-tok")
	req.Header.Set("Content-Type", "application/x-protobuf")
	rec := httptest.NewRecorder()
	c.r.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		c.t.Fatalf("ingest %s = %d", path, rec.Code)
	}
}

func (c *claimRig) delivered(counter string, n int, want string) {
	c.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for c.r.Stats().Snapshot().Counters[counter] < n && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	got, counters := c.ingest.seen(), c.r.Stats().Snapshot().Counters
	if counters[counter] < n || len(got) == 0 {
		c.t.Fatalf("delivered %v (counters %v), want %d %s to %s", got, counters, n, counter, want)
	}
	for _, p := range got {
		if p != want {
			c.t.Fatalf("delivered to %v (counters %v), want only %s", got, counters, want)
		}
	}
}

var traceID = []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

func TestAnEarlyTraceSpanFollowsItsSessionToTheRepositoryProject(t *testing.T) {
	t.Parallel()
	c := newClaimRig(t, 5*time.Second)
	now := time.Now().UTC()
	c.post("/v1/traces", spanBytes(t, traceID, "", "early", now))
	time.Sleep(time.Second)
	if got := c.ingest.seen(); len(got) != 0 {
		t.Fatalf("sent %v before the span's session was known", got)
	}
	c.post("/v1/traces", spanBytes(t, traceID, "s-trace", "session_loop", now))
	c.delivered("forwarded.traces", 2, "team-repo")
}

func TestATraceOnlyLogFollowsALaterSpanToTheRepositoryProject(t *testing.T) {
	t.Parallel()
	c := newClaimRig(t, 5*time.Second)
	now := time.Now().UTC()
	c.post("/v1/logs", traceLogBytes(t, traceID, "early log", now))
	time.Sleep(time.Second)
	if got := c.ingest.seen(); len(got) != 0 {
		t.Fatalf("sent %v before the log's trace was tied to a session", got)
	}
	c.post("/v1/traces", spanBytes(t, traceID, "s-trace", "session_loop", now))
	c.delivered("forwarded.logs", 1, "team-repo")
}

func TestAnUnclaimedLogGoesToTheDefaultWhenItsHoldExpires(t *testing.T) {
	t.Parallel()
	c := newClaimRig(t, 1500*time.Millisecond)
	c.post("/v1/logs", traceLogBytes(t, []byte{9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9}, "unclaimed log", time.Now().UTC()))
	time.Sleep(500 * time.Millisecond)
	if got := c.ingest.seen(); len(got) != 0 {
		t.Fatalf("sent %v to a default before the hold expired", got)
	}
	c.delivered("forwarded.logs", 1, "team-default")
}

func traceLogBytes(t *testing.T, traceID []byte, body string, at time.Time) []byte {
	t.Helper()
	b, err := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: uint64(at.UnixNano()), TraceId: traceID,
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}},
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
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
