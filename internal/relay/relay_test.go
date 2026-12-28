package relay

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const token = "local-token"

type upstream struct {
	mu       sync.Mutex
	srv      *httptest.Server
	requests []upstreamRequest
	status   int
	answer   http.HandlerFunc
}

type upstreamRequest struct {
	path, auth string
	body       []byte
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{status: http.StatusOK}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.requests = append(u.requests, upstreamRequest{r.URL.Path, r.Header.Get("Authorization"), body})
		status, answer := u.status, u.answer
		u.mu.Unlock()
		if answer != nil {
			answer(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) logs(t *testing.T) (byAuth map[string][]*logspb.LogRecord, projects map[string]string) {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	byAuth, projects = map[string][]*logspb.LogRecord{}, map[string]string{}
	for _, r := range u.requests {
		if r.path != "/v1/logs" {
			continue
		}
		var m logspb.LogsData
		if err := proto.Unmarshal(r.body, &m); err != nil {
			t.Fatal(err)
		}
		for _, rl := range m.ResourceLogs {
			projects[r.auth] = attr(rl.Resource.Attributes, semconv.MiradorProjectIDKey)
			for _, sl := range rl.ScopeLogs {
				byAuth[r.auth] = append(byAuth[r.auth], sl.LogRecords...)
			}
		}
	}
	return byAuth, projects
}

func attr(kvs []*commonpb.KeyValue, key string) string {
	for _, kv := range kvs {
		if kv.Key == key {
			if b, ok := kv.Value.GetValue().(*commonpb.AnyValue_BoolValue); ok {
				return strconv.FormatBool(b.BoolValue)
			}
			return kv.Value.GetStringValue()
		}
	}
	return ""
}

func kv(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: strValue(v)}
}

type fixture struct {
	mu       sync.Mutex
	claims   map[string]claim.Claim
	now      time.Time
	warnings []string
	version  string
	signIn   SignIn
	guides   map[string][]Guide
}

func (f *fixture) warned() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.warnings)
}

func newFixture() *fixture {
	return &fixture{now: time.Unix(1_800_000_000, 0), claims: map[string]claim.Claim{
		"A": {ProjectID: "p1", Tool: "claude-code"},
		"B": {ProjectID: "p2", Tool: "codex"},
		"D": {ProjectID: "p3"},
	}}
}

func (f *fixture) lookup(s string, _ time.Time) (claim.Claim, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.claims[s]
	return c, ok
}

func (f *fixture) guidesOf(_, s string) []Guide {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.guides[s]
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) relay(t *testing.T, u *upstream, policies map[string]Policy) (*Relay, *httptest.Server) {
	r := newRelay(Options{Dir: t.TempDir(),
		Version: f.version,
		SignIn:  f.signIn,
		Token:   token,
		Hold:    time.Minute,
		Lookup:  f.lookup,
		Guides:  f.guidesOf,
		Now:     f.clock,
		Warnf: func(format string, args ...any) {
			f.mu.Lock()
			f.warnings = append(f.warnings, fmt.Sprintf(format, args...))
			f.mu.Unlock()
		},
		Resolve: func(c claim.Claim) (Policy, error) {
			p, ok := policies[c.ProjectID]
			if !ok {
				return Policy{}, ErrNoKey
			}
			return p, nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	time.Sleep(10 * time.Millisecond)
	return r, srv
}

func allPolicies(u *upstream) map[string]Policy {
	return map[string]Policy{
		"p1": {Endpoint: u.srv.URL, Key: "key-p1", IncludePrompts: true, IncludeToolContent: true},
		"p2": {Endpoint: u.srv.URL, Key: "key-p2", IncludePrompts: false, IncludeToolContent: false},
	}
}

func mixedLogs() *logspb.LogsData {
	rec := func(key, sid, event string, extra ...*commonpb.KeyValue) *logspb.LogRecord {
		attrs := []*commonpb.KeyValue{kv("event.name", event)}
		if sid != "" {
			attrs = append(attrs, kv(key, sid))
		}
		return &logspb.LogRecord{Attributes: append(attrs, extra...)}
	}
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "agent")}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{
			rec("session.id", "A", "user_prompt", kv("prompt", "secret A")),
			rec("conversation.id", "B", "codex.user_prompt", kv("prompt", "secret B")),
			rec("conversation.id", "B", "codex.tool_result", kv("arguments", "{}"), kv("output", "ok"), kv("call_id", "c1")),
			rec("session.id", "C", "user_prompt", kv("prompt", "personal")),
			rec("session.id", "D", "user_prompt", kv("prompt", "not opted in")),
			rec("", "", "no_session"),
		}}},
	}}}
}

func post(t *testing.T, srv *httptest.Server, path string, body []byte, contentType, auth string, gz bool) int {
	t.Helper()
	if gz {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		_, _ = zw.Write(body)
		_ = zw.Close()
		body = b.Bytes()
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	if gz {
		req.Header.Set("Content-Encoding", "gzip")
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForCounters(t *testing.T, r *Relay, cond func(map[string]int) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c := r.Stats().Snapshot().Counters
		if cond(c) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out; counters %v", c)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRelayRoutesLogsPerClaimedSession(t *testing.T) {
	t.Parallel()
	for _, enc := range []struct {
		name, contentType string
		marshal           func(proto.Message) ([]byte, error)
		gzip              bool
	}{
		{"protobuf", "application/x-protobuf", proto.Marshal, false},
		{"json", "application/json", protojson.Marshal, false},
		{"protobuf-gzip", "application/x-protobuf", proto.Marshal, true},
	} {
		t.Run(enc.name, func(t *testing.T) {
			u := newUpstream(t)
			f := newFixture()
			r, srv := f.relay(t, u, allPolicies(u))
			body, err := enc.marshal(mixedLogs())
			if err != nil {
				t.Fatal(err)
			}
			if code := post(t, srv, "/v1/logs", body, enc.contentType, token, enc.gzip); code != http.StatusOK {
				t.Fatalf("export = %d", code)
			}
			waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 3 })
			got, projects := u.logs(t)
			if len(got["Bearer key-p1"]) != 1 || len(got["Bearer key-p2"]) != 2 || len(got) != 2 {
				t.Fatalf("forwarded by key = %v", got)
			}
			if projects["Bearer key-p1"] != "p1" || projects["Bearer key-p2"] != "p2" {
				t.Fatalf("project stamp = %v", projects)
			}
			if v := attr(got["Bearer key-p1"][0].Attributes, "prompt"); v != "secret A" {
				t.Fatalf("p1 prompt = %q", v)
			}
			for _, lr := range got["Bearer key-p2"] {
				if v := attr(lr.Attributes, "prompt"); v != "" && v != "[REDACTED]" {
					t.Fatalf("p2 prompt leaked: %q", v)
				}
				if attr(lr.Attributes, "arguments") != "" || attr(lr.Attributes, "output") != "" {
					t.Fatalf("p2 tool content leaked: %v", lr.Attributes)
				}
			}
			c := r.Stats().Snapshot().Counters
			if c["received.logs"] != 6 || c["dropped.no_session_id.logs"] != 1 || c["held_parts"] != 2 {
				t.Fatalf("stats = %v", c)
			}
			f.mu.Lock()
			f.now = f.now.Add(2 * time.Minute)
			f.mu.Unlock()
			r.sweep()
			c = r.Stats().Snapshot().Counters
			if c["dropped.policy_timeout.logs"] != 0 || c["dropped.unclaimed_expired.logs"] != 1 {
				t.Fatalf("after the hold: %v", c)
			}
			f.mu.Lock()
			f.now = f.now.Add(policyHold)
			f.mu.Unlock()
			r.sweep()
			if c = r.Stats().Snapshot().Counters; c["dropped.policy_timeout.logs"] != 1 {
				t.Fatalf("after the policy's hold: %v", c)
			}
		})
	}
}

func TestRelayStampsItsVersion(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	f.version = "1.2.3"
	r, srv := f.relay(t, u, allPolicies(u))
	for _, session := range []string{"A", "B"} {
		m := logsOf(session, 1)
		m.ResourceLogs[0].Resource.Attributes = []*commonpb.KeyValue{kv(semconv.TermaVersionKey, "0.0.1")}
		postProto(t, srv, "/v1/logs", m)
	}
	postProto(t, srv, "/v1/traces", &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
		{Name: "claude_code.tool", Attributes: []*commonpb.KeyValue{kv("session.id", "A")}},
	}}}}}})
	waitFor(t, func() bool {
		c := r.Stats().Snapshot().Counters
		return c["forwarded.logs"] == 2 && c["forwarded.traces"] == 1
	})
	u.checkStamps(t, map[string]map[string]string{semconv.TermaVersionKey: {"Bearer key-p1": "1.2.3", "Bearer key-p2": "1.2.3"}})
	u.mu.Lock()
	defer u.mu.Unlock()
	spans := 0
	for _, req := range u.requests {
		if req.path != "/v1/traces" {
			continue
		}
		var m tracepb.TracesData
		if err := proto.Unmarshal(req.body, &m); err != nil {
			t.Fatal(err)
		}
		for _, rs := range m.ResourceSpans {
			spans++
			if got := attr(rs.Resource.Attributes, semconv.TermaVersionKey); got != "1.2.3" {
				t.Errorf("span resource terma.version = %q, want 1.2.3", got)
			}
		}
	}
	if spans == 0 {
		t.Fatal("no span reached the host")
	}
}

func TestRelayHoldReleasesOrExpires(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	r, srv := f.relay(t, u, allPolicies(u))
	body, _ := proto.Marshal(mixedLogs())
	post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false)
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 3 })

	f.mu.Lock()
	f.now = f.now.Add(30 * time.Second)
	f.claims["C"] = claim.Claim{ProjectID: "p1"}
	f.mu.Unlock()
	r.sweep()
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 4 })

	e := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", "E"), kv("prompt", "personal")}}}}}}}}
	body, _ = proto.Marshal(e)
	post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false)
	f.mu.Lock()
	f.now = f.now.Add(2 * time.Minute)
	f.mu.Unlock()
	r.sweep()
	c := r.Stats().Snapshot().Counters
	if c["dropped.unclaimed_expired.logs"] != 1 || c["forwarded.logs"] != 4 {
		t.Fatalf("stats = %v", c)
	}
	if _, ok := r.Idle(); ok {
		t.Fatal("a held claimed part let the relay go idle")
	}
	f.mu.Lock()
	f.now = f.now.Add(policyHold)
	f.mu.Unlock()
	r.sweep()
	waitFor(t, func() bool { idle, ok := r.Idle(); return ok && idle >= 0 })
}

func TestRelaySplitsMetricPoints(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	r, srv := f.relay(t, u, allPolicies(u))
	point := func(sid string, v int64) *metricspb.NumberDataPoint {
		return &metricspb.NumberDataPoint{Attributes: []*commonpb.KeyValue{kv("session.id", sid)}, Value: &metricspb.NumberDataPoint_AsInt{AsInt: v}}
	}
	m := &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
		{Name: "claude_code.token.usage", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true, AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
			DataPoints: []*metricspb.NumberDataPoint{point("A", 10), point("B", 20), point("C", 30)}}}},
		{Name: "codex.turn.token_usage", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{DataPoints: []*metricspb.HistogramDataPoint{{Count: 1}}}}},
	}}}}}}
	body, _ := proto.Marshal(m)
	post(t, srv, "/v1/metrics", body, "application/x-protobuf", token, false)
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.metrics"] == 2 })
	c := r.Stats().Snapshot().Counters
	if c["received.metrics"] != 4 || c["dropped.no_session_id.metrics"] != 1 {
		t.Fatalf("stats = %v", c)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, req := range u.requests {
		var got metricspb.MetricsData
		if err := proto.Unmarshal(req.body, &got); err != nil {
			t.Fatal(err)
		}
		sum := got.ResourceMetrics[0].ScopeMetrics[0].Metrics[0].GetSum()
		if len(sum.DataPoints) != 1 || !sum.IsMonotonic || sum.AggregationTemporality != metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA {
			t.Fatalf("%s got %v", req.auth, sum)
		}
		want := map[string]int64{"Bearer key-p1": 10, "Bearer key-p2": 20}[req.auth]
		if sum.DataPoints[0].GetAsInt() != want {
			t.Fatalf("%s got point %d, want %d", req.auth, sum.DataPoints[0].GetAsInt(), want)
		}
	}
}

func TestRelaySplitsSpans(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	r, srv := f.relay(t, u, allPolicies(u))
	turn, early := []byte("0123456789abcdef"), []byte("fedcba9876543210")
	tr := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
		{Name: "claude_code.tool", Attributes: []*commonpb.KeyValue{kv("session.id", "A"), kv("full_command", "ls")}},
		{Name: "session_task.turn", TraceId: turn, Attributes: []*commonpb.KeyValue{kv("thread.id", "B")}},
		{Name: "handle_responses", TraceId: turn},
		{Name: "tool.child", TraceId: early},
		{Name: "orphan"},
	}}}}}}
	body, _ := proto.Marshal(tr)
	post(t, srv, "/v1/traces", body, "application/x-protobuf", token, false)
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.traces"] == 3 })
	if c := r.Stats().Snapshot().Counters; c["dropped.no_session_id.traces"] != 1 || c["held_parts"] != 1 {
		t.Fatalf("stats = %v", c)
	}
	later := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
		{Name: "session_task.turn", TraceId: early, Attributes: []*commonpb.KeyValue{kv("thread.id", "B")}},
	}}}}}}
	body, _ = proto.Marshal(later)
	post(t, srv, "/v1/traces", body, "application/x-protobuf", token, false)
	r.sweep()
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.traces"] == 5 })
}

func TestRelayNamesTracesBySessionLoop(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	r, srv := f.relay(t, u, allPolicies(u))
	loop, other := []byte("1111111111111111"), []byte("2222222222222222")
	work := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
		{Name: "turn_context.build", TraceId: loop, Attributes: []*commonpb.KeyValue{kv("thread.id", "12")}},
		{Name: "persist_rollout_items", TraceId: loop},
		{Name: "list_models", TraceId: other, Attributes: []*commonpb.KeyValue{kv("thread_id", "8")}},
	}}}}}}
	body, _ := proto.Marshal(work)
	post(t, srv, "/v1/traces", body, "application/x-protobuf", token, false)
	r.sweep()
	if c := r.Stats().Snapshot().Counters; c["forwarded.traces"] != 0 {
		t.Fatalf("spans of an unnamed trace left before it was named: %v", c)
	}
	end := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
		{Name: "session_loop", TraceId: loop, Attributes: []*commonpb.KeyValue{kv("thread_id", "B"), kv("thread.id", "8")}},
	}}}}}}
	body, _ = proto.Marshal(end)
	post(t, srv, "/v1/traces", body, "application/x-protobuf", token, false)
	r.sweep()
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.traces"] == 3 })
	if c := r.Stats().Snapshot().Counters; c["held_parts"] < 1 {
		t.Fatalf("stats = %v", c)
	}
}

func TestRelayRefusesWithoutToken(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	r, srv := f.relay(t, u, allPolicies(u))
	body, _ := proto.Marshal(mixedLogs())
	for _, auth := range []string{"", "wrong"} {
		if code := post(t, srv, "/v1/logs", body, "application/x-protobuf", auth, false); code != http.StatusUnauthorized {
			t.Fatalf("auth %q got %d", auth, code)
		}
	}
	if c := r.Stats().Snapshot().Counters; c["received.logs"] != 0 || c["refused_unauthorized"] != 2 {
		t.Fatalf("stats = %v", c)
	}
}

func TestRelayAcceptsTheTokenInThePath(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	r, srv := f.relay(t, u, allPolicies(u))
	body, _ := proto.Marshal(mixedLogs())
	for path, want := range map[string]int{
		"/" + token + "/v1/logs":                http.StatusOK,
		"/" + token + "x/v1/logs":               http.StatusUnauthorized,
		"/wrong/v1/logs":                        http.StatusNotFound,
		"/" + token[:len(token)-1] + "/v1/logs": http.StatusNotFound,
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/x-protobuf")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		refused := resp.StatusCode/100 == 4
		if want == http.StatusOK && resp.StatusCode != want || want != http.StatusOK && !refused {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
	if c := r.Stats().Snapshot().Counters; c["received.logs"] == 0 {
		t.Fatalf("the path-token export was not received: %v", c)
	}
}

func TestRelayUpstreamRefusalIsFinal(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	u.status = http.StatusBadRequest
	f := newFixture()
	r, srv := f.relay(t, u, allPolicies(u))
	body, _ := proto.Marshal(mixedLogs())
	post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false)
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["dropped.upstream_refused_400.logs"] == 3 })
	if _, ok := r.Idle(); ok {
		t.Fatal("a relay holding records is not idle")
	}
	if c := r.Stats().Snapshot().Counters; c["upstream_retries"] != 0 {
		t.Fatalf("a refusal was retried: %v", c)
	}
	waitFor(t, func() bool { return countFiles(t, filepath.Join(r.opts.Dir, deadDir)) > 0 })
	if w := f.warned(); !slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "refused") }) {
		t.Fatalf("no warning for the refusal: %q", w)
	}
}

func TestRelayRefusedKeyIsRetriedNotDropped(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	u.status = http.StatusForbidden
	f := newFixture()
	r, srv := f.relay(t, u, allPolicies(u))
	body, _ := proto.Marshal(mixedLogs())
	post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false)
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["upstream_retries"] >= 2 })
	c := r.Stats().Snapshot().Counters
	if sum(c, "dropped.upstream_") != 0 || sum(c, "forwarded.") != 0 {
		t.Fatalf("a refused key dropped or delivered: %v", c)
	}
	if n := countFiles(t, r.opts.Dir); n != 2 {
		t.Fatalf("outbox holds %d parts, want the two projects' 2", n)
	}
}

func webPage(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "<!DOCTYPE html><html><body>The network answered</body></html>")
	}
}

func TestRelayKeepsRecordsTheNetworkAnsweredFor(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]http.HandlerFunc{
		"sign-in page":           webPage(http.StatusOK),
		"block page, bad method": webPage(http.StatusMethodNotAllowed),
		"block page, forbidden":  webPage(http.StatusForbidden),
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://login.network.test/", http.StatusFound)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := newUpstream(t)
			u.answer = answer
			f := newFixture()
			r, srv := f.relay(t, u, allPolicies(u))
			body, _ := proto.Marshal(mixedLogs())
			post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false)
			waitFor(t, func() bool { return r.Stats().Snapshot().Counters["upstream_retries"] >= 2 })
			c := r.Stats().Snapshot().Counters
			if sum(c, "dropped.upstream_") != 0 || sum(c, "forwarded.") != 0 {
				t.Fatalf("records Terma never saw were dropped or counted as delivered: %v", c)
			}
			u.mu.Lock()
			u.answer = nil
			u.mu.Unlock()
			waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 3 })
		})
	}
}

func TestAProxysSizeLimitDropsOnlyThePartOverIt(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	u := newUpstream(t)
	u.answer = func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > limit {
			webPage(http.StatusRequestEntityTooLarge)(w, r)
		}
	}
	dir := t.TempDir()
	rt := route{account: sendas.NoPersonLane, project: "p1", tool: "claude-code", repo: noRepo}
	for i, text := range []string{"before", strings.Repeat("x", 2*limit), "after"} {
		body, _ := proto.Marshal(logsOf("A", 1, kv("text", text)))
		if err := (outbox{dir}).put(rt, config.Repository{}, newEntry(time.Now().Add(time.Duration(i)), Logs, 1), body); err != nil {
			t.Fatal(err)
		}
	}
	r := newRelay(Options{Dir: dir, Token: token, Resolve: func(claim.Claim) (Policy, error) { return allPolicies(u)["p1"], nil }})
	runRelay(t, r)
	waitFor(t, func() bool {
		c := r.Stats().Snapshot().Counters
		return c["forwarded.logs"] == 2 && c["dropped.upstream_refused_413.logs"] == 1
	})
}

func TestAPartWaitsForANeverStoredPolicyOnlyPolicyHold(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	dir := t.TempDir()
	var mu sync.Mutex
	readable := false
	r := newRelay(Options{Dir: dir, Token: token, Hold: time.Minute, Lookup: f.lookup, Now: f.clock,
		Resolve: func(c claim.Claim) (Policy, error) {
			mu.Lock()
			defer mu.Unlock()
			if c.ProjectID != "p3" || !readable {
				return Policy{}, ErrNoKey
			}
			return Policy{Endpoint: u.srv.URL, Key: "key-p3"}, nil
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	advance := func(d time.Duration) {
		f.mu.Lock()
		f.now = f.now.Add(d)
		f.mu.Unlock()
		r.cache.expire(f.clock().Add(time.Hour))
		r.sweep()
	}

	postProto(t, srv, "/v1/logs", logsOf("D", 1))
	waitForCounters(t, r, func(c map[string]int) bool { return c["held_parts"] == 1 })
	advance(policyHold - time.Minute)
	if !r.Holding() {
		t.Fatal("a part waiting for its project's policy was dropped within the hold")
	}
	mu.Lock()
	readable = true
	mu.Unlock()
	advance(time.Second)
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.logs"] == 1 })
	if got, projects := u.logs(t); len(got["Bearer key-p3"]) != 1 || projects["Bearer key-p3"] != "p3" {
		t.Fatalf("forwarded by key = %v, projects %v", got, projects)
	}

	mu.Lock()
	readable = false
	mu.Unlock()
	r.hold(&part{signal: Logs, session: "Z", msg: logsOf("Z", 1), records: 1, start: true, at: f.clock()}, false)
	advance(3 * time.Minute)
	f.claim("Z", claim.Claim{ProjectID: "p3"})
	advance(time.Second)
	advance(policyHold - time.Minute)
	if c := r.Stats().Snapshot().Counters; c["dropped.policy_timeout.logs"] != 0 || !r.Holding() {
		t.Fatalf("a part was given less than policyHold for its policy: %v", c)
	}
	advance(time.Minute)
	if c := r.Stats().Snapshot().Counters; c["dropped.policy_timeout.logs"] != 1 || r.Holding() {
		t.Fatalf("a part outlived policyHold: %v, holding %v", c, r.Holding())
	}
	if l, err := ReadOutboxLosses(dir); err != nil || l.Counts[lostPolicyTimeout] != 1 {
		t.Fatalf("losses = %+v, %v; want the part counted as policy_timeout", l, err)
	}
}

func TestAnUpdateWaitsForAPolicyOnlyPolicyHold(t *testing.T) {
	t.Parallel()
	f := newFixture()
	r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, Lookup: f.lookup, Now: f.clock,
		Resolve: func(claim.Claim) (Policy, error) { return Policy{}, ErrNoKey }})
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	postProto(t, srv, "/v1/logs", logsOf("D", 1))
	r.sweep()
	if r.Quiesce(0) {
		t.Fatal("a relay that holds a part quiesced")
	}
	f.mu.Lock()
	f.now = f.now.Add(policyHold)
	f.mu.Unlock()
	r.sweep()
	if !r.Quiesce(0) {
		t.Fatal("an update still waits for a part past policyHold")
	}
}

func TestAPolicyWaitLostToTheHoldsRoomOrAStopIsCounted(t *testing.T) {
	t.Parallel()
	f := newFixture()
	dir := t.TempDir()
	r := newRelay(Options{Dir: dir, Token: token, Hold: time.Minute, Lookup: f.lookup, Now: f.clock,
		Resolve: func(claim.Claim) (Policy, error) { return Policy{}, ErrNoKey }})
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	r.hold(&part{signal: Logs, session: "D", msg: logsOf("D", 1), records: maxHeld + 1}, true)
	r.sweep()
	if l, err := ReadOutboxLosses(dir); err != nil || l.Counts[lostPolicyTimeout] != maxHeld+1 {
		t.Fatalf("losses = %+v, %v; want the refused part counted", l, err)
	}
	postProto(t, srv, "/v1/logs", logsOf("D", 1))
	r.dropHeldAtExit()
	if l, err := ReadOutboxLosses(dir); err != nil || l.Counts[lostPolicyTimeout] != maxHeld+2 {
		t.Fatalf("losses = %+v, %v; want the part dropped at exit counted", l, err)
	}
}

func TestAPolicyReadTooLateAtExitIsCounted(t *testing.T) {
	t.Parallel()
	f := newFixture()
	dir := t.TempDir()
	var readable atomic.Bool
	r := newRelay(Options{Dir: dir, Token: token, Hold: time.Minute, Lookup: f.lookup, Now: f.clock,
		Resolve: func(claim.Claim) (Policy, error) {
			if !readable.Load() {
				return Policy{}, ErrNoKey
			}
			return Policy{Endpoint: "http://127.0.0.1:1", Key: "key-p3"}, nil
		}})
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	postProto(t, srv, "/v1/logs", logsOf("D", 1))
	readable.Store(true)
	r.dropHeldAtExit()
	if l, err := ReadOutboxLosses(dir); err != nil || l.Counts[lostPolicyTimeout] != 1 {
		t.Fatalf("losses = %+v, %v; want the claimed part dropped at exit counted", l, err)
	}
}

func TestQuiesceDroppingPolicyWaitsWaitsForEveryOtherPart(t *testing.T) {
	t.Parallel()
	f := newFixture()
	r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, Lookup: f.lookup, Now: f.clock,
		Resolve: func(claim.Claim) (Policy, error) { return Policy{}, ErrNoKey }})
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	postProto(t, srv, "/v1/logs", logsOf("unclaimed", 1))
	postProto(t, srv, "/v1/logs", logsOf("D", 1))
	if r.Quiesce(0) || r.QuiesceDroppingPolicyWaits(0) {
		t.Fatal("an update dropped a part that waits for its session's claim")
	}
	f.mu.Lock()
	f.now = f.now.Add(2 * time.Minute)
	f.mu.Unlock()
	r.sweep()
	if r.Quiesce(0) || !r.QuiesceDroppingPolicyWaits(0) {
		t.Fatal("an update past its pause wait still waits for a part waiting for its policy")
	}
}
