package relay

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

type limitedCloud struct {
	srv      *httptest.Server
	mu       sync.Mutex
	down     bool
	refused  int
	requests int
	records  []string
}

func newLimitedCloud(t *testing.T) *limitedCloud {
	c := &limitedCloud{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			body, _ = gzip.NewReader(r.Body)
		}
		data, err := io.ReadAll(io.LimitReader(body, 4<<20+1))
		if err != nil || len(data) > 4<<20 {
			c.refused++
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.requests++
		c.records = append(c.records, recordsIn(t, Signal(filepath.Base(r.URL.Path)), data)...)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *limitedCloud) got() (records []string, requests, refused int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.records), c.requests, c.refused
}

func recordsIn(t *testing.T, sig Signal, data []byte) (out []string) {
	msg := emptySignalMessage(sig)
	if err := proto.Unmarshal(data, msg); err != nil {
		t.Error(err)
		return nil
	}
	see := func(res *resourcepb.Resource, scope *commonpb.InstrumentationScope, attrs []*commonpb.KeyValue) {
		out = append(out, attr(res.GetAttributes(), "service.instance.id")+"/"+scope.GetName()+"/"+attr(attrs, "call_id"))
	}
	switch m := msg.(type) {
	case *logspb.LogsData:
		for _, rl := range m.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, r := range sl.LogRecords {
					see(rl.Resource, sl.Scope, r.Attributes)
				}
			}
		}
	case *tracepb.TracesData:
		for _, rs := range m.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					see(rs.Resource, ss.Scope, s.Attributes)
				}
			}
		}
	case *metricspb.MetricsData:
		for _, rm := range m.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, mt := range sm.Metrics {
					for _, p := range mt.GetSum().GetDataPoints() {
						see(rm.Resource, sm.Scope, p.Attributes)
					}
				}
			}
		}
	}
	return out
}

func sizedExport(sig Signal, sizes ...int) (msg proto.Message, want []string) {
	attrs := func(i int) []*commonpb.KeyValue {
		return []*commonpb.KeyValue{kv("session.id", "A"), kv("call_id", strconv.Itoa(i)), kv("prompt", strings.Repeat("x", sizes[i]))}
	}
	msg = emptySignalMessage(sig)
	half := (len(sizes) + 1) / 2
	for g, span := range [][2]int{{0, half}, {half, len(sizes)}} {
		res := &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.instance.id", fmt.Sprint("r", g))}}
		scope := &commonpb.InstrumentationScope{Name: fmt.Sprint("s", g)}
		var logs []*logspb.LogRecord
		var spans []*tracepb.Span
		var points []*metricspb.NumberDataPoint
		for i := span[0]; i < span[1]; i++ {
			want = append(want, fmt.Sprintf("r%d/s%d/%d", g, g, i))
			logs = append(logs, &logspb.LogRecord{Attributes: attrs(i)})
			spans = append(spans, &tracepb.Span{Name: "s", TraceId: []byte("0123456789abcdef"), Attributes: attrs(i)})
			points = append(points, &metricspb.NumberDataPoint{Attributes: attrs(i)})
		}
		switch m := msg.(type) {
		case *logspb.LogsData:
			m.ResourceLogs = append(m.ResourceLogs, &logspb.ResourceLogs{Resource: res, ScopeLogs: []*logspb.ScopeLogs{{Scope: scope, LogRecords: logs}}})
		case *tracepb.TracesData:
			m.ResourceSpans = append(m.ResourceSpans, &tracepb.ResourceSpans{Resource: res, ScopeSpans: []*tracepb.ScopeSpans{{Scope: scope, Spans: spans}}})
		case *metricspb.MetricsData:
			m.ResourceMetrics = append(m.ResourceMetrics, &metricspb.ResourceMetrics{Resource: res, ScopeMetrics: []*metricspb.ScopeMetrics{{Scope: scope,
				Metrics: []*metricspb.Metric{{Name: "m", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: points}}}}}}})
		}
	}
	return msg, want
}

func limitedRelay(t *testing.T, c *limitedCloud, dir string, routed bool) (*Relay, *httptest.Server) {
	pol := Policy{Endpoint: c.srv.URL, Account: accountA, IncludePrompts: true, IncludeToolContent: true}
	opts := Options{Dir: dir, SignIn: &testSignIn{account: accountA},
		Resolve: func(claim.Claim) (Policy, error) { return pol, nil },
		Lookup: func(string, time.Time) (claim.Claim, bool) {
			return claim.Claim{ProjectID: "p1", Tool: "claude-code", Kind: claim.KindRepository, Repository: config.Repository{Origin: "github.com/a/r1"}}, true
		},
	}
	if routed {
		opts.Router = &stubRouter{active: true,
			routeFn: func(rec Record) Routed {
				return Routed{Outcome: Send, Queued: Queued{Enrollment: "enr_a", Project: "proj_a", Account: rec.Account, Kind: "repository"}}
			},
			resolveFn: func(_, _, _ string) (Policy, error) { return pol, nil },
		}
	}
	return startProjectRelay(t, opts)
}

func eachQueue(t *testing.T, run func(t *testing.T, routed bool)) {
	for name, routed := range map[string]bool{"pre-routing": false, "routed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, routed)
		})
	}
}

func evenly(n, size int) []int { return slices.Repeat([]int{size}, n) }

func TestAnExportOverTheServersLimitArrivesWhole(t *testing.T) {
	t.Parallel()
	eachQueue(t, func(t *testing.T, routed bool) {
		for _, sig := range []Signal{Logs, Traces, Metrics} {
			t.Run(string(sig), func(t *testing.T) {
				c := newLimitedCloud(t)
				dir := t.TempDir()
				r, srv := limitedRelay(t, c, dir, routed)
				msg, want := sizedExport(sig, evenly(105, 100<<10)...)
				if code := post(t, srv, "/v1/"+string(sig), mustMarshal(t, msg), "application/x-protobuf", token, false); code != http.StatusOK {
					t.Fatalf("answered %d", code)
				}
				waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded."+string(sig)] == len(want) })
				if got, requests, refused := c.got(); !slices.Equal(got, want) || refused != 0 || requests > 6 {
					t.Fatalf("%d records in %d requests, %d refused, in order %v; want the %d in order", len(got), requests, refused, slices.Equal(got, want), len(want))
				}
			})
		}
	})
}

func TestARecordTooLargeForTheServerIsCountedAndTheRestArrive(t *testing.T) {
	t.Parallel()
	eachQueue(t, func(t *testing.T, routed bool) {
		c := newLimitedCloud(t)
		dir := t.TempDir()
		r, srv := limitedRelay(t, c, dir, routed)
		sizes := evenly(20, 1<<10)
		sizes[7] = 5 << 20
		msg, want := sizedExport(Logs, sizes...)
		post(t, srv, "/v1/logs", mustMarshal(t, msg), "application/x-protobuf", token, false)
		waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 19 })
		waitFor(t, func() bool { return countFiles(t, filepath.Join(dir, deadDir)) == 1 })
		if got, _, _ := c.got(); !slices.Equal(got, slices.Delete(want, 7, 8)) {
			t.Fatalf("arrived %v", got)
		}
		losses, err := ReadOutboxLosses(dir)
		if err != nil || losses.Counts[tooLarge] != 1 || r.Stats().Snapshot().Counters["dropped.upstream_too_large.logs"] != 1 {
			t.Fatalf("losses %+v (%v), counters %v; want the one record", losses, err, r.Stats().Snapshot().Counters)
		}
	})
}

func TestASplitExportSurvivesARestart(t *testing.T) {
	t.Parallel()
	eachQueue(t, func(t *testing.T, routed bool) {
		c := newLimitedCloud(t)
		c.down = true
		dir := t.TempDir()
		msg, want := sizedExport(Logs, evenly(60, 100<<10)...)
		t.Run("while the server is down", func(t *testing.T) {
			_, srv := limitedRelay(t, c, dir, routed)
			post(t, srv, "/v1/logs", mustMarshal(t, msg), "application/x-protobuf", token, false)
		})
		c.mu.Lock()
		c.down = false
		c.mu.Unlock()
		r, _ := limitedRelay(t, c, dir, routed)
		waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == len(want) })
		if got, _, refused := c.got(); !slices.Equal(got, want) || refused != 0 {
			t.Fatalf("%d records, %d refused; want the %d once each, in order", len(got), refused, len(want))
		}
	})
}

func TestAnExportThatFitsIsNotSplit(t *testing.T) {
	t.Parallel()
	msg, _ := sizedExport(Logs, evenly(39, 100<<10)...)
	p := &part{signal: Logs, msg: msg, records: 39}
	if got := fit(p); len(got) != 1 || got[0] != p {
		t.Fatalf("a %d byte export became %d", proto.Size(msg), len(got))
	}
}
