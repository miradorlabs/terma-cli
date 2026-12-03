package relay

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

type sessionlessRig struct {
	router *stubRouter
	t      *testing.T
	f      *fixture
	r      *Relay
	srv    *httptest.Server
	sender atomic.Int64
}

func newSessionlessRig(t *testing.T) *sessionlessRig {
	t.Helper()
	up := newSignInUpstream(t)
	rig := &sessionlessRig{t: t, f: newFixture()}
	rig.f.claims = map[string]claim.Claim{
		"s_other": {Profile: "default", Account: accountA, Kind: claim.KindRepository, ProjectID: "proj_repo", Tool: "codex"},
	}
	router := &stubRouter{
		active: true,
		routeFn: func(rec Record) Routed {
			if rec.Placed {
				return Routed{Outcome: Send, Queued: Queued{Enrollment: "enr_repo", Project: "proj_repo", Account: rec.Account, Kind: "repository", Session: rec.Session}}
			}
			return Routed{Outcome: Hold, Why: WhyUnknown, Queued: Queued{Enrollment: "enr_default", Project: "proj_default", Account: rec.Account, Kind: "unknown", Session: rec.Session}}
		},
		resolveFn: func(_, _, account string) (Policy, error) {
			return Policy{Endpoint: up.srv.URL, Account: account, IncludePrompts: true, IncludeToolContent: true}, nil
		},
	}
	rig.router = router
	rig.r = newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, TraceHold: time.Minute, Lookup: rig.f.lookup, Now: rig.f.clock,
		SignIn: &testSignIn{account: accountA}, Router: router,
		PeerPID: func(netip.AddrPort, netip.AddrPort) (int, bool) { pid := int(rig.sender.Load()); return pid, pid != 0 }})
	var stop func()
	rig.srv, stop = startRelay(t, rig.r)
	t.Cleanup(stop)
	return rig
}

func (rig *sessionlessRig) send(pid int64, path string, m proto.Message) {
	rig.t.Helper()
	rig.sender.Store(pid)
	body, err := proto.Marshal(m)
	if err != nil {
		rig.t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, rig.srv.URL+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		rig.t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func (rig *sessionlessRig) expire() map[string]int {
	rig.f.mu.Lock()
	rig.f.now = rig.f.now.Add(2 * time.Minute)
	rig.f.mu.Unlock()
	rig.r.sweep()
	return rig.r.Stats().Snapshot().Counters
}

var sessionlessTrace = []byte("0123456789abcdef")

func traceOnlyLog() *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: &resourcepb.Resource{},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{TraceId: sessionlessTrace}}}}}}}
}

func spanNaming(session string) *tracepb.TracesData {
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: &resourcepb.Resource{},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{Name: "session_loop", TraceId: sessionlessTrace, Attributes: []*commonpb.KeyValue{kv("session.id", session)}}}}}}}}
}

func TestASessionlessLogWhoseProcessStopsBeingCollectedNeverReachesTheDefault(t *testing.T) {
	t.Parallel()
	for name, remap := range map[string]bool{"its trace is mapped to another session meanwhile": true, "nothing else happens": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionlessRig(t)
			rig.r.learnProcess(4242, "s_pid")
			rig.send(4242, "/v1/logs", traceOnlyLog())
			if c := rig.r.Stats().Snapshot().Counters; c["forwarded.logs"] != 0 {
				t.Fatalf("stats = %v, want the log held", c)
			}
			rig.f.mu.Lock()
			rig.f.claims["s_pid"] = claim.Claim{PIDs: []int{4242}, Profile: "default", Account: accountA}
			rig.f.mu.Unlock()
			if remap {
				rig.send(999, "/v1/traces", spanNaming("s_other"))
			}
			if c := rig.expire(); c["forwarded.logs"] != 0 || c["dropped.not_collected.logs"] != 1 {
				t.Fatalf("stats = %v, want the log dropped as not collected and never sent", c)
			}
		})
	}
}

func TestASessionlessLogWithNoProcessIsDroppedWhateverItsTrace(t *testing.T) {
	t.Parallel()
	rig := newSessionlessRig(t)
	rig.send(0, "/v1/logs", traceOnlyLog())
	rig.send(999, "/v1/traces", spanNaming("s_other"))
	if c := rig.expire(); c["forwarded.logs"] != 0 || c["dropped.no_session_id.logs"] != 1 {
		t.Fatalf("stats = %v, want the log dropped as no_session_id, as main does", c)
	}
}

func TestASessionlessRecordIsAdmittedFromOneRoutingSnapshot(t *testing.T) {
	t.Parallel()
	rig := newSessionlessRig(t)
	reads := 0
	rig.router.unplacedFn = func() (bool, string) {
		reads++
		if reads == 1 {
			return false, "state-1/enr_default"
		}
		return true, ""
	}
	rig.send(0, "/v1/logs", traceOnlyLog())
	c := rig.r.Stats().Snapshot().Counters
	if c["dropped.no_session_id.logs"] != 0 || c["held_parts"]+c["forwarded.logs"] == 0 {
		t.Fatalf("stats = %v after %d routing reads; want the record held or sent, never dropped", c, reads)
	}
}
