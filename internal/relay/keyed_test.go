package relay

import (
	"sync"
	"testing"
	"time"

	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func TestRecordsSayWhetherTheyCanStillBeCorrelated(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	var mu sync.Mutex
	var routed []Record
	router := &stubRouter{active: true, routeFn: func(rec Record) Routed {
		mu.Lock()
		routed = append(routed, rec)
		mu.Unlock()
		return Routed{Outcome: Hold, Why: WhyUnknown}
	}}
	claims := map[string]claim.Claim{
		"s_proc": {PIDs: []int{4242}, Profile: "default", Account: accountA, Kind: claim.KindRepository, ProjectID: "proj_repo", Tool: "codex"},
	}
	r := newRelay(Options{
		Dir: t.TempDir(), Now: func() time.Time { return now }, Hold: time.Hour, TraceHold: time.Hour,
		SignIn: &testSignIn{account: accountA}, Router: router,
		Lookup: func(session string, _ time.Time) (claim.Claim, bool) { c, ok := claims[session]; return c, ok },
	})
	runRelay(t, r)
	r.learnProcess(4242, "s_proc")

	metric := func(pid int, key string) Record {
		t.Helper()
		md := &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
				Name: "m",
				Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
					{StartTimeUnixNano: uint64(now.UnixNano()), TimeUnixNano: uint64(now.UnixNano())},
				}}},
			}}}},
		}}}
		p := &part{signal: Metrics, msg: md, records: 1, pid: pid, session: key, account: accountA, arrived: now, idx: r.currentIndex()}
		p.at = earliest(p.msg)
		p.startAt, p.endAt = intervalOf(p.msg)
		mu.Lock()
		routed = nil
		mu.Unlock()
		r.decideTeams(key, p)
		mu.Lock()
		defer mu.Unlock()
		if len(routed) != 1 {
			t.Fatalf("routed %d records for %s, want 1", len(routed), key)
		}
		return routed[0]
	}

	if rec := metric(4242, procKey(4242)); !rec.Keyed || rec.Session != "" || rec.Placed {
		t.Fatalf("a metric of a running process = %+v, want it keyed by its PID with no session yet", rec)
	}
	if rec := metric(0, tracePrefix+"0102030405060708090a0b0c0d0e0f10"); !rec.Keyed || rec.Session != "" {
		t.Fatalf("a span known only by its trace ID = %+v, want it keyed", rec)
	}
	if rec := metric(0, procKey(0)); rec.Keyed {
		t.Fatalf("a record with no session, trace ID or PID = %+v, want it unkeyed", rec)
	}

	r.mu.Lock()
	r.index.procs[4242].exitedAt = now.Add(-exitGrace - time.Second)
	r.mu.Unlock()
	if rec := metric(4242, procKey(4242)); rec.Session != "s_proc" || !rec.Placed || rec.Placement.ProjectID != "proj_repo" {
		t.Fatalf("the metric once its process exited = %+v, want it placed by the session's claim", rec)
	}
}
