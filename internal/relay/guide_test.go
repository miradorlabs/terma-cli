package relay

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func agentReply(sessionKey, session, event string) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv(semconv.TermaGuideIDKey, "forged"), kv(semconv.TermaGuideSourceKey, "forged")}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			Attributes: []*commonpb.KeyValue{kv("event.name", event), kv(sessionKey, session)},
		}}}},
	}}}
}

type forwardedGuide struct {
	id, source string
	version    *commonpb.AnyValue
	sources    int
}

func (u *upstream) guidesByEvent(t *testing.T) map[string]forwardedGuide {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[string]forwardedGuide{}
	for _, req := range u.requests {
		var m logspb.LogsData
		if req.path != "/v1/logs" || proto.Unmarshal(req.body, &m) != nil {
			continue
		}
		for _, rl := range m.ResourceLogs {
			g := forwardedGuide{id: attr(rl.Resource.Attributes, semconv.TermaGuideIDKey), source: attr(rl.Resource.Attributes, semconv.TermaGuideSourceKey)}
			for _, a := range rl.Resource.Attributes {
				switch a.Key {
				case semconv.TermaGuideVersionKey:
					g.version = a.Value
				case semconv.TermaGuideSourceKey:
					g.sources++
				}
			}
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					out[attr(lr.Attributes, "event.name")] = g
				}
			}
		}
	}
	return out
}

func TestRelayStampsTheSessionsDeliveredGuideOnAgentReplies(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	f.claim("claude-s", claim.Claim{ProjectID: "p1", Tool: "claude-code"})
	f.claim("codex-s", claim.Claim{ProjectID: "p1", Tool: "codex"})
	f.claim("bare-s", claim.Claim{ProjectID: "p1", Tool: "claude-code"})
	f.guides = map[string][]Guide{
		"claude-s": {{ID: "default", Version: 10, Source: semconv.TermaGuideSourceServer}},
		"codex-s":  {{ID: "team", Version: 3, Source: semconv.TermaGuideSourceOverride}},
	}
	r, srv := f.relay(t, u, allPolicies(u))
	for _, m := range []*logspb.LogsData{
		agentReply("session.id", "claude-s", "claude_code.api_request"),
		agentReply("conversation.id", "codex-s", "codex.sse_event"),
		agentReply("session.id", "bare-s", "claude_code.user_prompt"),
	} {
		postProto(t, srv, "/v1/logs", m)
	}
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 3 })
	got := u.guidesByEvent(t)
	for event, want := range map[string]struct {
		id, source string
		version    int64
	}{
		"claude_code.api_request": {"default", semconv.TermaGuideSourceServer, 10},
		"codex.sse_event":         {"team", semconv.TermaGuideSourceOverride, 3},
	} {
		g, ok := got[event]
		if !ok {
			t.Fatalf("%s not forwarded: %v", event, got)
		}
		v, isInt := g.version.GetValue().(*commonpb.AnyValue_IntValue)
		if g.id != want.id || g.source != want.source || g.sources != 1 || !isInt || v.IntValue != want.version {
			t.Errorf("%s guide = %+v, want %+v", event, g, want)
		}
	}
	if g := got["claude_code.user_prompt"]; g.id != "" || g.source != "" || g.version != nil {
		t.Errorf("a session with no delivered guide carries %+v", g)
	}
}

func forgedGuide(extra ...*commonpb.KeyValue) []*commonpb.KeyValue {
	return append([]*commonpb.KeyValue{kv(semconv.TermaGuideIDKey, "forged"), kv(semconv.TermaGuideVersionKey, "forged"), kv(semconv.TermaGuideSourceKey, "forged")}, extra...)
}

func TestTheGuideSurvivesWithheldContentAndAForgedOneDoesNot(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]bool{"withheld": false, "included": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := newUpstream(t)
			f := newFixture()
			f.guides = map[string][]Guide{"A": {{ID: "default", Version: 10, Source: semconv.TermaGuideSourceServer}}}
			r, srv := f.relay(t, u, map[string]Policy{"p1": {Endpoint: u.srv.URL, Key: "key-p1", IncludePrompts: content, IncludeToolContent: content}})
			postProto(t, srv, "/v1/logs", &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
				Resource: &resourcepb.Resource{Attributes: forgedGuide()},
				ScopeLogs: []*logspb.ScopeLogs{{
					Scope:      &commonpb.InstrumentationScope{Attributes: forgedGuide()},
					LogRecords: []*logspb.LogRecord{{Attributes: forgedGuide(kv("event.name", "user_prompt"), kv("session.id", "A"))}},
				}},
			}}})
			waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.logs"] == 1 })
			g := u.guidesByEvent(t)["user_prompt"]
			if g.id != "default" || g.version.GetIntValue() != 10 || g.source != semconv.TermaGuideSourceServer {
				t.Errorf("guide sent = %+v", g)
			}
			u.mu.Lock()
			for _, req := range u.requests {
				if strings.Contains(string(req.body), "forged") {
					t.Errorf("an agent's own guide value was sent: %q", req.body)
				}
			}
			u.mu.Unlock()
			for name := range r.Stats().Snapshot().Counters {
				if strings.HasPrefix(name, "unclassified") {
					t.Errorf("counted %s", name)
				}
			}
		})
	}
}

func TestStripRemovesAForgedGuideFromEverySite(t *testing.T) {
	t.Parallel()
	scope := func() *commonpb.InstrumentationScope {
		return &commonpb.InstrumentationScope{Attributes: forgedGuide()}
	}
	res := func() *resourcepb.Resource { return &resourcepb.Resource{Attributes: forgedGuide()} }
	exemplars := func() []*metricspb.Exemplar { return []*metricspb.Exemplar{{FilteredAttributes: forgedGuide()}} }
	number := func() []*metricspb.NumberDataPoint {
		return []*metricspb.NumberDataPoint{{Attributes: forgedGuide(), Exemplars: exemplars()}}
	}
	for name, msg := range map[Signal]proto.Message{
		Logs: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: res(), ScopeLogs: []*logspb.ScopeLogs{{
			Scope: scope(), LogRecords: []*logspb.LogRecord{{Attributes: forgedGuide()}}}}}}},
		Traces: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: res(), ScopeSpans: []*tracepb.ScopeSpans{{
			Scope: scope(), Spans: []*tracepb.Span{{Attributes: forgedGuide(), Events: []*tracepb.Span_Event{{Attributes: forgedGuide()}}, Links: []*tracepb.Span_Link{{Attributes: forgedGuide()}}}}}}}}},
		Metrics: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: res(), ScopeMetrics: []*metricspb.ScopeMetrics{{
			Scope: scope(), Metrics: []*metricspb.Metric{
				{Metadata: forgedGuide(), Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: number()}}},
				{Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: number()}}},
				{Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{DataPoints: []*metricspb.HistogramDataPoint{{Attributes: forgedGuide(), Exemplars: exemplars()}}}}},
				{Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{DataPoints: []*metricspb.ExponentialHistogramDataPoint{{Attributes: forgedGuide(), Exemplars: exemplars()}}}}},
				{Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: []*metricspb.SummaryDataPoint{{Attributes: forgedGuide()}}}}},
			}}}}}},
	} {
		strip(&part{signal: name, msg: msg}, guideKeys...)
		if body := mustMarshal(t, msg); strings.Contains(string(body), "forged") {
			t.Errorf("%s keeps a forged guide: %v", name, msg)
		}
	}
}

func TestTheGuideFollowsTheAccountTheRecordsGoUnder(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	signIn := &testSignIn{account: accountA}
	r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, ClaimCacheTTL: time.Hour, SignIn: signIn,
		Lookup: func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
		Guides: func(account, _ string) []Guide {
			if account != accountA {
				return nil
			}
			return []Guide{{ID: "default", Version: 10, Source: semconv.TermaGuideSourceServer}}
		},
		Resolve: func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: u.srv.URL, IncludePrompts: true, IncludeToolContent: true}, nil
		}})
	runRelay(t, r)
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	postProto(t, srv, "/v1/logs", agentReply("session.id", "s", "before"))
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.logs"] == 1 })
	signIn.set(accountB)
	postProto(t, srv, "/v1/logs", agentReply("session.id", "s", "after"))
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.logs"] == 2 })
	got := u.guidesByEvent(t)
	if g, ok := got["before"]; !ok || g.id != "default" {
		t.Errorf("guide under the account it was delivered to = %+v, %v", g, ok)
	}
	if g, ok := got["after"]; !ok || g.id != "" || g.version != nil || g.source != "" {
		t.Errorf("guide under the next account = %+v, %v", g, ok)
	}
}

func TestHeldSpansCarryTheGuideOfTheSessionTheyTurnOutToBelongTo(t *testing.T) {
	t.Parallel()
	const pid = 4242
	u := newUpstream(t)
	f := newFixture()
	f.claim("A", claim.Claim{ProjectID: "p1", Tool: "claude-code", PIDs: []int{pid}})
	f.guides = map[string][]Guide{
		"A": {{ID: "team-a", Version: 10, Source: semconv.TermaGuideSourceServer}},
		"B": {{ID: "team-b", Version: 11, Source: semconv.TermaGuideSourceServer}},
	}
	r, srv := f.relay(t, u, allPolicies(u))
	spans := func(ss ...*tracepb.Span) *tracepb.TracesData {
		return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: &resourcepb.Resource{}, ScopeSpans: []*tracepb.ScopeSpans{{Spans: ss}}}}}
	}
	trace := []byte("fedcba9876543210")
	postProto(t, srv, "/v1/traces", spans(&tracepb.Span{Name: "held", TraceId: trace}))
	waitForCounters(t, r, func(c map[string]int) bool { return c["held_parts"] == 1 })
	postProto(t, srv, "/v1/traces", spans(&tracepb.Span{Name: "names", TraceId: trace, Attributes: []*commonpb.KeyValue{kv("thread.id", "B")}}))
	r.sweep()
	r.learnProcess(pid, "A")
	r.mu.Lock()
	r.index.procs[pid].exitedAt = f.clock().Add(-exitGrace - time.Second)
	r.mu.Unlock()
	for _, p := range []*part{
		{session: procKey(pid), msg: spans(&tracepb.Span{Name: "process"})},
		{session: tracePrefix + "00", msg: spans(&tracepb.Span{Name: "unnamed trace"})},
	} {
		p.signal, p.records, p.pid, p.at, p.arrived, p.account = Traces, 1, pid, f.clock(), f.clock(), r.account()
		r.route(p)
	}
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.traces"] == 4 })
	got := map[string]string{}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, req := range u.requests {
		var m tracepb.TracesData
		if err := proto.Unmarshal(req.body, &m); err != nil {
			t.Fatal(err)
		}
		for _, rs := range m.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, sp := range ss.Spans {
					got[sp.Name] = attr(rs.Resource.GetAttributes(), semconv.TermaGuideIDKey)
				}
			}
		}
	}
	for name, want := range map[string]string{"held": "team-b", "names": "team-b", "process": "team-a", "unnamed trace": "team-a"} {
		if got[name] != want {
			t.Errorf("%s guide = %q, want %q", name, got[name], want)
		}
	}
}

func TestRecordsCarryTheGuideInForceWhenTheyWereMade(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	first, second := f.clock().Add(-2*time.Hour), f.clock().Add(-time.Hour)
	f.guides = map[string][]Guide{"A": {
		{ID: "old", Version: 10, Source: semconv.TermaGuideSourceServer, Since: first},
		{ID: "new", Version: 11, Source: semconv.TermaGuideSourceOverride, Since: second},
	}}
	r, srv := f.relay(t, u, allPolicies(u))
	ns := func(at time.Time) uint64 { return uint64(at.UnixNano()) }
	times := map[string]time.Time{
		"undelivered": first.Add(-time.Second), "before": second.Add(-time.Second), "at the switch": second, "after": second.Add(time.Second),
	}
	id := kv("session.id", "A")
	var logs []*logspb.LogRecord
	var spans []*tracepb.Span
	var points []*metricspb.NumberDataPoint
	for name, at := range times {
		logs = append(logs, &logspb.LogRecord{TimeUnixNano: ns(at), Attributes: []*commonpb.KeyValue{kv("event.name", name), id}})
		spans = append(spans, &tracepb.Span{Name: name, StartTimeUnixNano: ns(at), EndTimeUnixNano: ns(at.Add(time.Minute)), Attributes: []*commonpb.KeyValue{id}})
		points = append(points, &metricspb.NumberDataPoint{StartTimeUnixNano: ns(first.Add(-time.Hour)), TimeUnixNano: ns(at), Attributes: []*commonpb.KeyValue{kv("type", name), id}})
	}
	postProto(t, srv, "/v1/logs", &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: &resourcepb.Resource{}, ScopeLogs: []*logspb.ScopeLogs{{LogRecords: logs}}}}})
	postProto(t, srv, "/v1/traces", &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: &resourcepb.Resource{}, ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}}}}})
	postProto(t, srv, "/v1/metrics", &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: &resourcepb.Resource{}, ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
		{Name: "claude_code.token.usage", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA, DataPoints: points}}},
	}}}}}})
	waitForCounters(t, r, func(c map[string]int) bool {
		return c["forwarded.logs"] == 4 && c["forwarded.traces"] == 4 && c["forwarded.metrics"] == 4
	})
	got := map[string]string{}
	see := func(signal, name string, res *resourcepb.Resource) {
		if _, seen := got[signal+name]; seen {
			t.Errorf("%s %q was sent twice", signal, name)
		}
		got[signal+name] = attr(res.GetAttributes(), semconv.TermaGuideIDKey)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, req := range u.requests {
		switch req.path {
		case "/v1/logs":
			var m logspb.LogsData
			mustUnmarshal(t, req.body, &m)
			for _, rl := range m.ResourceLogs {
				for _, lr := range rl.ScopeLogs[0].LogRecords {
					see("logs ", attr(lr.Attributes, "event.name"), rl.Resource)
				}
			}
		case "/v1/traces":
			var m tracepb.TracesData
			mustUnmarshal(t, req.body, &m)
			for _, rs := range m.ResourceSpans {
				for _, sp := range rs.ScopeSpans[0].Spans {
					see("traces ", sp.Name, rs.Resource)
				}
			}
		case "/v1/metrics":
			var m metricspb.MetricsData
			mustUnmarshal(t, req.body, &m)
			for _, rm := range m.ResourceMetrics {
				for _, pt := range rm.ScopeMetrics[0].Metrics[0].GetSum().DataPoints {
					see("metrics ", attr(pt.Attributes, "type"), rm.Resource)
				}
			}
		}
	}
	for _, signal := range []string{"logs ", "traces ", "metrics "} {
		for name, want := range map[string]string{"undelivered": "", "before": "old", "at the switch": "new", "after": "new"} {
			if g, sent := got[signal+name]; !sent || g != want {
				t.Errorf("%s%s guide = %q (sent %v), want %q", signal, name, g, sent, want)
			}
		}
	}
}

func TestARecordNewerThanTheCachedGuidesReadsThemAgain(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_800_000_000, 0)
	now, reads := start, 0
	r := newRelay(Options{Dir: t.TempDir(), Token: token, ClaimCacheTTL: time.Hour, Now: func() time.Time { return now },
		Guides: func(string, string) []Guide {
			reads++
			return []Guide{{ID: "default", Version: reads, Source: "server"}}
		}})
	for _, step := range []struct {
		until time.Time
		want  int
	}{{start.Add(-time.Second), 1}, {start.Add(-time.Second), 1}, {start.Add(time.Second), 2}} {
		if got := r.guides("a", "s", step.until); got[0].Version != step.want {
			t.Fatalf("until %v = read %d, want %d", step.until, got[0].Version, step.want)
		}
		now = now.Add(time.Millisecond)
	}
	r.cache.expire(now.Add(2 * time.Minute))
	if len(r.cache.guides) != 0 {
		t.Fatal("an old session's guides stayed cached")
	}
}

func mustUnmarshal(t *testing.T, body []byte, m proto.Message) {
	t.Helper()
	if err := proto.Unmarshal(body, m); err != nil {
		t.Fatal(err)
	}
}
