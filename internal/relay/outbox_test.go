package relay

import (
	"bytes"
	"compress/gzip"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && strings.HasSuffix(d.Name(), pbSuffix) && !strings.HasPrefix(d.Name(), ".tmp-") {
			n++
		}
		return nil
	})
	return n
}

func TestRelayOutboxSurvivesARestart(t *testing.T) {
	t.Parallel()
	var up atomic.Bool
	var got atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		got.Add(1)
	}))
	defer host.Close()
	dir := t.TempDir()
	f := newFixture()
	resolve := func(claim.Claim) (Policy, error) {
		return Policy{Endpoint: host.URL, Key: "k", IncludePrompts: true, IncludeToolContent: true}, nil
	}

	first := newRelay(Options{Dir: dir, Token: token, Lookup: f.lookup, Resolve: resolve, Grace: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { first.Run(ctx); close(done) }()
	srv := httptest.NewServer(first.Handler())
	for range 3 {
		body, _ := proto.Marshal(logsOf("A", 2))
		if code := post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false); code != http.StatusOK {
			t.Fatalf("export: %d", code)
		}
	}
	srv.Close()
	waitFor(t, func() bool { return first.Stats().Snapshot().Counters["upstream_retries"] >= 1 })
	cancel()
	<-done
	c := first.Stats().Snapshot().Counters
	if c["queued_at_exit.logs"] != 6 || sum(c, "dropped.") != 0 || c["forwarded.logs"] != 0 {
		t.Fatalf("first relay: %v", c)
	}
	if n := countFiles(t, dir); n != 3 {
		t.Fatalf("outbox holds %d parts after the first relay, want 3", n)
	}

	up.Store(true)
	second := newRelay(Options{Dir: dir, Token: token, Lookup: f.lookup, Resolve: resolve})
	runRelay(t, second)
	waitFor(t, func() bool { return second.Stats().Snapshot().Counters["forwarded.logs"] == 6 })
	if c := second.Stats().Snapshot().Counters; c["recovered_from_outbox"] != 6 {
		t.Fatalf("second relay: %v", c)
	}
	if got.Load() != 1 {
		t.Fatalf("the recovered parts took %d requests, want 1 merged", got.Load())
	}
	waitFor(t, func() bool { return countFiles(t, dir) == 0 })
}

func TestRelayWritesNothingUnclaimed(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	u.status = http.StatusServiceUnavailable
	f := newFixture()
	f.claim("C", marked(f.now))
	r, srv := f.relay(t, u, allPolicies(u))
	body, _ := proto.Marshal(mixedLogs())
	post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false)
	waitFor(t, func() bool { return countFiles(t, r.opts.Dir) == 2 })
	_ = filepath.WalkDir(r.opts.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		data, _ := os.ReadFile(p)
		for _, secret := range []string{"personal", "not opted in", "secret B"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s holds %q", p, secret)
			}
		}
		return nil
	})
	for _, want := range []string{"p1", "p2"} {
		if _, err := os.Stat(filepath.Join(r.opts.Dir, accountPrefix+sendas.NoPersonLane, want)); err != nil {
			t.Errorf("no outbox for %s: %v", want, err)
		}
	}
	if c := r.Stats().Snapshot().Counters; c["dropped.not_collected.logs"] != 1 {
		t.Errorf("the marked session's record was not dropped: %v", c)
	}
}

func TestRelayKeylessOutboxDoesNotKeepTheRelayBusy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rt := route{account: sendas.NoPersonLane, project: "p1", tool: "claude-code", repo: noRepo}
	e := newEntry(time.Now(), Logs, 2)
	body, _ := proto.Marshal(logsOf("A", 2))
	if err := (outbox{dir}).put(rt, config.Repository{}, e, body); err != nil {
		t.Fatal(err)
	}
	f := newFixture()
	r := newRelay(Options{Dir: dir, Token: token, Lookup: f.lookup, Now: f.clock})
	runRelay(t, r)
	waitFor(t, func() bool { _, idle := r.Idle(); return idle })
	if n := countFiles(t, dir); n != 1 {
		t.Fatalf("a keyless part was removed: %d files", n)
	}
}

func TestOutboxJanitorBounds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	o := outbox{dir}
	rt := route{account: sendas.NoPersonLane, project: "p1", tool: noTool, repo: noRepo}
	old := newEntry(time.Now(), Logs, 4)
	body := []byte("x")
	if err := o.put(rt, config.Repository{}, old, body); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-maxOutboxAge - time.Hour)
	_ = os.Chtimes(filepath.Join(o.routeDir(rt), old.name), past, past)
	fresh := newEntry(time.Now(), Logs, 1)
	if err := o.put(rt, config.Repository{}, fresh, body); err != nil {
		t.Fatal(err)
	}
	r := newRelay(Options{Dir: dir, Token: token})
	removed := r.sweepOutbox(time.Now())
	if len(removed[rt]) != 1 || removed[rt][0].name != old.name || r.Stats().Snapshot().Counters["dropped.outbox_expired.logs"] != 4 {
		t.Fatalf("removed %v: %v", removed, r.Stats().Snapshot().Counters)
	}
	if entries, _ := o.list(rt); len(entries) != 1 || entries[0].name != fresh.name {
		t.Fatalf("left %v", entries)
	}
}

func TestOutboxJanitorRemovesEmptyRoutes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	o := outbox{dir}
	repo := config.Repository{Origin: "github.com/acme/web"}
	done := routeOf(sendas.NoPersonLane, claim.Claim{ProjectID: "p1", Tool: "codex", Repository: repo})
	busy := routeOf(sendas.NoPersonLane, claim.Claim{ProjectID: "p2", Tool: "codex", Repository: repo})
	for _, rt := range []route{done, busy} {
		if err := o.put(rt, repo, newEntry(time.Now(), Logs, 1), []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := o.list(done)
	o.remove(done, entries)
	if err := os.WriteFile(filepath.Join(o.routeDir(done), config.TempPrefix+"1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRelay(Options{Dir: dir, Token: token})
	r.sweepOutbox(time.Now())
	if _, err := os.Stat(filepath.Join(dir, done.project)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the sent route's directories survived: %v", err)
	}
	if got := o.identity(busy); got != repo {
		t.Fatalf("the busy route lost its repository: %v", got)
	}
	if err := o.put(done, repo, newEntry(time.Now(), Logs, 1), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if got := o.identity(done); got != repo {
		t.Fatalf("a new part did not restore the route's repository: %v", got)
	}
}

func TestOutboxRouteKeepsItsRepository(t *testing.T) {
	t.Parallel()
	o := outbox{t.TempDir()}
	repo := config.Repository{Origin: "github.com/acme/web"}
	rt := routeOf(sendas.NoPersonLane, claim.Claim{ProjectID: "p1", Tool: "codex", Repository: repo})
	if rt.repo == noRepo || !validRoute(rt) {
		t.Fatalf("routeOf gave %v", rt)
	}
	if routeOf(sendas.NoPersonLane, claim.Claim{ProjectID: "p1"}).repo != noRepo {
		t.Fatal("no repository did not route to noRepo")
	}
	e := newEntry(time.Now(), Logs, 1)
	if err := o.put(rt, repo, e, []byte("x")); err != nil {
		t.Fatal(err)
	}
	routes, err := o.routes()
	if err != nil || len(routes) != 1 || routes[0] != rt {
		t.Fatalf("routes() = %v, %v; want [%v]", routes, err, rt)
	}
	if entries, _ := o.list(rt); len(entries) != 1 || entries[0] != e {
		t.Fatalf("list = %v", entries)
	}
	if got := o.identity(rt); got != repo {
		t.Fatalf("identity = %+v, want %+v", got, repo)
	}
}

func TestOutboxEntryNames(t *testing.T) {
	t.Parallel()
	e := newEntry(time.Unix(0, 42), Traces, 7)
	got, ok := parseEntry(e.name)
	if !ok || got != e {
		t.Fatalf("parseEntry(%q) = %+v, %v", e.name, got, ok)
	}
	for _, bad := range []string{".tmp-123", "1-2-logs.pb", "x-000001-logs-1.pb", "1-000001-bogus-1.pb", "1-000001-logs-1.json"} {
		if _, ok := parseEntry(bad); ok {
			t.Errorf("parseEntry accepted %q", bad)
		}
	}
	if validRoute(route{account: sendas.NoPersonLane, project: "../x", tool: noTool, repo: noRepo}) || validRoute(route{account: sendas.NoPersonLane, project: "p", tool: "a/b", repo: noRepo}) ||
		validRoute(route{account: sendas.NoPersonLane, project: "p", tool: noTool, repo: ".."}) || validRoute(route{account: sendas.NoPersonLane, project: "p", tool: noTool}) {
		t.Fatal("validRoute admitted a path")
	}
}

func TestPartialSuccess(t *testing.T) {
	t.Parallel()
	inner := protowire.AppendTag(nil, 2, protowire.BytesType)
	inner = protowire.AppendString(inner, "bad records")
	inner = protowire.AppendTag(inner, 1, protowire.VarintType)
	inner = protowire.AppendVarint(inner, 5)
	resp := protowire.AppendTag(nil, 1, protowire.BytesType)
	resp = protowire.AppendBytes(resp, inner)
	if got := partialSuccess(resp); got != 5 {
		t.Fatalf("partialSuccess = %d, want 5", got)
	}
	for _, b := range [][]byte{nil, []byte("{}"), {0xff, 0xff}} {
		if got := partialSuccess(b); got != 0 {
			t.Fatalf("partialSuccess(%q) = %d", b, got)
		}
	}
}

func TestBackoffAndJitter(t *testing.T) {
	t.Parallel()
	if got := nextBackoff(0, 0); got != minBackoff {
		t.Fatalf("first backoff %v", got)
	}
	if got := nextBackoff(maxBackoff, 0); got != maxBackoff {
		t.Fatalf("capped backoff %v", got)
	}
	if got := nextBackoff(time.Hour, refusedBackoff); got != maxRefusedBackoff {
		t.Fatalf("refused backoff %v", got)
	}
	for range 1000 {
		d := jitter(10*time.Second, 0)
		if d < 8*time.Second || d > 12*time.Second {
			t.Fatalf("jitter out of ±20%%: %v", d)
		}
		if d := jitter(time.Second, 3*time.Second); d < 3*time.Second {
			t.Fatalf("jitter under the floor: %v", d)
		}
	}
	if retryAfter("120") != 2*time.Minute || retryAfter("99999") != maxRetryAfter || retryAfter("soon") != 0 {
		t.Fatal("retryAfter")
	}
}

func TestRelayQueuedPartsFollowTheCurrentContentPolicy(t *testing.T) {
	t.Parallel()
	var up atomic.Bool
	var got [][]byte
	var mu sync.Mutex
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
	}))
	defer host.Close()
	dir := t.TempDir()
	f := newFixture()
	policy := func(prompts bool) func(claim.Claim) (Policy, error) {
		return func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: host.URL, Key: "k", IncludePrompts: prompts, IncludeToolContent: true}, nil
		}
	}
	first := newRelay(Options{Dir: dir, Token: token, Lookup: f.lookup, Resolve: policy(true), Grace: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { first.Run(ctx); close(done) }()
	srv := httptest.NewServer(first.Handler())
	body, _ := proto.Marshal(logsOf("A", 1, kv("event.name", "user_prompt"), kv("prompt", "TERMA_QUEUED_SECRET")))
	post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false)
	srv.Close()
	waitFor(t, func() bool { return first.Stats().Snapshot().Counters["upstream_retries"] >= 1 })
	cancel()
	<-done

	up.Store(true)
	second := newRelay(Options{Dir: dir, Token: token, Lookup: f.lookup, Resolve: policy(false)})
	runRelay(t, second)
	waitFor(t, func() bool { return second.Stats().Snapshot().Counters["forwarded.logs"] == 1 })
	mu.Lock()
	defer mu.Unlock()
	for _, b := range got {
		if strings.Contains(string(b), "TERMA_QUEUED_SECRET") {
			t.Fatal("a prompt queued before prompts were turned off reached upstream")
		}
	}
	if c := second.Stats().Snapshot().Counters; c["withheld_at_send_records"] == 0 {
		t.Fatalf("nothing was withheld at delivery: %v", c)
	}
}

func TestAPartAgesOutFromWhenItArrived(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	o := outbox{dir}
	rt := route{account: sendas.NoPersonLane, project: "p1", tool: noTool, repo: noRepo}
	held := newEntry(time.Now().Add(-maxOutboxAge-time.Hour), Logs, 2)
	if err := o.put(rt, config.Repository{}, held, []byte("x")); err != nil {
		t.Fatal(err)
	}
	r := newRelay(Options{Dir: dir, Token: token})
	if removed := r.sweepOutbox(time.Now()); len(removed[rt]) != 1 {
		t.Fatalf("removed %v; want the part past its time since it arrived", removed)
	}
}

func TestMergeBodiesWireParityAndMalformedRejection(t *testing.T) {
	t.Parallel()
	marshal := func(m proto.Message) []byte {
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	t.Run("logs_parity", func(t *testing.T) {
		m1 := logsOf("A", 2, kv("prompt", "first"))
		m2 := logsOf("B", 3, kv("prompt", "second"))
		bodies := [][]byte{marshal(m1), marshal(m2)}
		merged, err := mergeBodies(Logs, bodies)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(merged, bytes.Join(bodies, nil)) {
			t.Fatal("mergeBodies did not concatenate wire bytes directly")
		}
		var got logspb.LogsData
		if err := proto.Unmarshal(merged, &got); err != nil {
			t.Fatal(err)
		}
		want := &logspb.LogsData{ResourceLogs: append(m1.ResourceLogs, m2.ResourceLogs...)}
		if !proto.Equal(&got, want) {
			t.Fatalf("merged logs differ from proto merge")
		}
	})
	t.Run("traces_parity", func(t *testing.T) {
		m1 := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "s1")}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				Name: "span-1", TraceId: bytes.Repeat([]byte{1}, 16), SpanId: bytes.Repeat([]byte{2}, 8),
			}}}},
		}}}
		m2 := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "s2")}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				Name: "span-2", TraceId: bytes.Repeat([]byte{3}, 16), SpanId: bytes.Repeat([]byte{4}, 8),
			}}}},
		}}}
		bodies := [][]byte{marshal(m1), marshal(m2)}
		merged, err := mergeBodies(Traces, bodies)
		if err != nil {
			t.Fatal(err)
		}
		var got tracepb.TracesData
		if err := proto.Unmarshal(merged, &got); err != nil {
			t.Fatal(err)
		}
		want := &tracepb.TracesData{ResourceSpans: append(m1.ResourceSpans, m2.ResourceSpans...)}
		if !proto.Equal(&got, want) {
			t.Fatalf("merged traces differ from proto merge")
		}
	})
	t.Run("metrics_parity", func(t *testing.T) {
		m1 := &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "m1")}},
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
				Name: "c1", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1}}}}},
			}}}},
		}}}
		m2 := &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "m2")}},
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
				Name: "c2", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{Value: &metricspb.NumberDataPoint_AsInt{AsInt: 2}}}}},
			}}}},
		}}}
		bodies := [][]byte{marshal(m1), marshal(m2)}
		merged, err := mergeBodies(Metrics, bodies)
		if err != nil {
			t.Fatal(err)
		}
		var got metricspb.MetricsData
		if err := proto.Unmarshal(merged, &got); err != nil {
			t.Fatal(err)
		}
		want := &metricspb.MetricsData{ResourceMetrics: append(m1.ResourceMetrics, m2.ResourceMetrics...)}
		if !proto.Equal(&got, want) {
			t.Fatalf("merged metrics differ from proto merge")
		}
	})
	t.Run("malformed_rejected", func(t *testing.T) {
		good := marshal(logsOf("A", 1))
		badCases := []struct {
			name string
			body []byte
		}{
			{"truncated_tag", []byte{0xff}},
			{"zero_field_num", []byte{0x00}},
			{"truncated_bytes_field", []byte{0x0a, 0x10, 0x01, 0x02}},
			{"truncated_fixed64", []byte{0x09, 0x01, 0x02}},
			{"deprecated_group", []byte{0x0b, 0x0c}},
			{"non_otlp_varint_field1", []byte{0x08, 0x01}},
			{"non_otlp_field2", []byte{0x12, 0x01, 0x00}},
			{"ascii_garbage", []byte("xx")},
		}
		for _, bc := range badCases {
			if _, err := mergeBodies(Logs, [][]byte{good, bc.body}); err == nil {
				t.Errorf("%s: mergeBodies accepted malformed wire payload %x", bc.name, bc.body)
			}
		}
	})
}

func TestMergedBatchIsolatesInnerCorruptOutboxEntry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		pol       Policy
		badStatus int
		wantDrop  string
	}{
		{
			name:      "restrictive_policy_catches_in_filter",
			pol:       Policy{Key: "k", IncludePrompts: false, IncludeToolContent: false},
			badStatus: http.StatusBadRequest,
			wantDrop:  "dropped.policy_signal_or_content.logs",
		},
		{
			name:      "permissive_policy_splits_on_503",
			pol:       Policy{Key: "k", IncludePrompts: true, IncludeToolContent: true},
			badStatus: http.StatusServiceUnavailable,
			wantDrop:  "dropped.outbox_unreadable.logs",
		},
		{
			name:      "permissive_policy_splits_on_400",
			pol:       Policy{Key: "k", IncludePrompts: true, IncludeToolContent: true},
			badStatus: http.StatusBadRequest,
			wantDrop:  "dropped.upstream_refused_400.logs",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var gotLogs []*logspb.LogsData
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				var m logspb.LogsData
				if err := proto.Unmarshal(b, &m); err != nil {
					w.WriteHeader(tc.badStatus)
					return
				}
				mu.Lock()
				gotLogs = append(gotLogs, &m)
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			defer host.Close()

			dir := t.TempDir()
			o := outbox{dir}
			rt := route{account: sendas.NoPersonLane, project: "p1", tool: "claude-code", repo: noRepo}
			good1, err := proto.Marshal(logsOf("A", 1, kv("event.name", "api_request")))
			if err != nil {
				t.Fatal(err)
			}
			corruptInner := []byte{0x0a, 0x02, 0xff, 0xff}
			good2, err := proto.Marshal(logsOf("B", 1, kv("event.name", "api_request")))
			if err != nil {
				t.Fatal(err)
			}
			base := time.Now()
			for i, body := range [][]byte{good1, corruptInner, good2} {
				if err := o.put(rt, config.Repository{}, newEntry(base.Add(time.Duration(i)), Logs, 1), body); err != nil {
					t.Fatal(err)
				}
			}

			pol := tc.pol
			pol.Endpoint = host.URL
			f := newFixture()
			r := newRelay(Options{
				Dir:    dir,
				Token:  token,
				Lookup: f.lookup,
				Resolve: func(claim.Claim) (Policy, error) {
					return pol, nil
				},
			})
			runRelay(t, r)
			waitFor(t, func() bool {
				c := r.Stats().Snapshot().Counters
				return c["forwarded.logs"] == 2 && c[tc.wantDrop] == 1
			})
			waitFor(t, func() bool { return countFiles(t, o.routeDir(rt)) == 0 })

			mu.Lock()
			defer mu.Unlock()
			sessions := map[string]bool{}
			for _, m := range gotLogs {
				for _, rl := range m.ResourceLogs {
					for _, sl := range rl.ScopeLogs {
						for _, lr := range sl.LogRecords {
							sessions[attr(lr.Attributes, "session.id")] = true
						}
					}
				}
			}
			if !sessions["A"] || !sessions["B"] {
				t.Fatalf("healthy siblings lost alongside corrupt inner entry: got sessions %v", sessions)
			}
		})
	}
}

func TestASlowUplinkDrainsTheBacklogThenMergesFullyAgain(t *testing.T) {
	t.Parallel()
	const parts, onSlowLink = 200, 8
	for name, tc := range map[string]struct {
		endpoint string
		gzipped  bool
	}{
		"terma":         {config.DefaultOTLPURL, true},
		"own_collector": {"https://collector.example", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				rt := projectRoute{sendas.NoPersonLane, "enr_1", "claude-code"}
				var want []string
				size := 0
				for i := range parts {
					noise := make([]byte, 4<<10)
					_, _ = crand.Read(noise)
					body := mustMarshal(t, logsOf("S", 1, kv("part", strconv.Itoa(i)), kv("noise", strings.Repeat(hex.EncodeToString(noise), 2))))
					if err := (outbox{dir: dir}).putProject(rt, Queued{Enrollment: "enr_1", Project: "p1", Account: sendas.NoPersonLane, Session: "S"}, newEntry(time.Now().Add(time.Duration(i)), Logs, 1), body); err != nil {
						t.Fatal(err)
					}
					want, size = append(want, strconv.Itoa(i)), len(body)
				}
				var mu sync.Mutex
				var got []string
				largest := 0
				uplink := roundTripper(func(req *http.Request) (*http.Response, error) {
					body, _ := io.ReadAll(req.Body)
					mu.Lock()
					slow := len(got) < onSlowLink
					mu.Unlock()
					if slow {
						select {
						case <-time.After(time.Duration(len(body)) * 10 * time.Second / time.Duration(size)):
						case <-req.Context().Done():
							return nil, req.Context().Err()
						}
					}
					if gzipped := req.Header.Get("Content-Encoding") == "gzip"; gzipped != tc.gzipped {
						t.Errorf("gzip sent to %s: %v, want %v", req.URL.Host, gzipped, tc.gzipped)
					} else if gzipped {
						zr, err := gzip.NewReader(bytes.NewReader(body))
						if err != nil {
							return nil, err
						}
						body, _ = io.ReadAll(zr)
					}
					var m logspb.LogsData
					if err := proto.Unmarshal(body, &m); err != nil {
						return nil, err
					}
					mu.Lock()
					defer mu.Unlock()
					for _, rl := range m.ResourceLogs {
						got = append(got, attr(rl.ScopeLogs[0].LogRecords[0].Attributes, "part"))
					}
					largest = max(largest, len(m.ResourceLogs))
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				})
				pol := Policy{Endpoint: tc.endpoint, Key: "k", IncludePrompts: true, IncludeToolContent: true}
				router := &stubRouter{active: true, resolveFn: func(_, _, _ string) (Policy, error) { return pol, nil }}
				runRelay(t, newRelay(Options{Dir: dir, Token: token, HTTP: &http.Client{Transport: uplink}, Router: router}))
				time.Sleep(time.Hour)
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(got, want) {
					t.Fatalf("delivered %d parts of %d in an hour, want each once and in order", len(got), parts)
				}
				if largest != maxMergeFiles {
					t.Errorf("the largest batch after the link recovered had %d parts, want %d", largest, maxMergeFiles)
				}
			})
		})
	}
}
