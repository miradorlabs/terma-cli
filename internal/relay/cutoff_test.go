package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

var cut = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func cutAt(d time.Duration) uint64 { return uint64(cut.Add(d).UnixNano()) }

func cutNamed(name string) []*commonpb.KeyValue { return []*commonpb.KeyValue{kv("name", name)} }

func cutLogsOf(records ...*logspb.LogRecord) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: records}}}}}
}

func cutSpansOf(spans ...*tracepb.Span) *tracepb.TracesData {
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}}}}}
}

func cutMetricsOf(ms ...*metricspb.Metric) *metricspb.MetricsData {
	return &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: ms}}}}}
}

func keptNames(msg proto.Message) []string {
	var out []string
	b, _ := protojson.Marshal(msg)
	for _, s := range strings.Split(string(b), `"stringValue":"`)[1:] {
		out = append(out, s[:strings.IndexByte(s, '"')])
	}
	slices.Sort(out)
	return out
}

func cutPoint(name string, start, end uint64, ex ...*metricspb.Exemplar) *metricspb.NumberDataPoint {
	return &metricspb.NumberDataPoint{StartTimeUnixNano: start, TimeUnixNano: end, Attributes: cutNamed(name), Exemplars: ex}
}

func cutExemplar(name string, t uint64) *metricspb.Exemplar {
	return &metricspb.Exemplar{TimeUnixNano: t, FilteredAttributes: cutNamed(name)}
}

func TestDropBeforeLaneKeepsOnlyRecordsMadeAtOrAfterTheCutoff(t *testing.T) {
	t.Parallel()
	over := uint64(math.MaxInt64) + 1
	for _, c := range []struct {
		name    string
		msg     proto.Message
		dropped int
		kept    []string
	}{
		{"logs", cutLogsOf(
			&logspb.LogRecord{TimeUnixNano: cutAt(-1), Attributes: cutNamed("log-1ns-before")},
			&logspb.LogRecord{TimeUnixNano: cutAt(0), Attributes: cutNamed("log-at-cutoff")},
			&logspb.LogRecord{TimeUnixNano: cutAt(time.Second), ObservedTimeUnixNano: cutAt(-time.Second), Attributes: cutNamed("log-observed-before")},
			&logspb.LogRecord{ObservedTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("log-observed-only")},
			&logspb.LogRecord{ObservedTimeUnixNano: cutAt(-time.Second), Attributes: cutNamed("log-observed-only-before")},
			&logspb.LogRecord{Attributes: cutNamed("log-untimed")},
			&logspb.LogRecord{TimeUnixNano: over, Attributes: cutNamed("log-overflow")},
			nil,
		), 5, []string{"log-at-cutoff", "log-observed-only"}},
		{"traces", cutSpansOf(
			&tracepb.Span{StartTimeUnixNano: cutAt(time.Second), EndTimeUnixNano: cutAt(2 * time.Second), Attributes: cutNamed("span-after")},
			&tracepb.Span{StartTimeUnixNano: cutAt(-time.Second), EndTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("span-straddling")},
			&tracepb.Span{EndTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("span-no-start")},
			&tracepb.Span{StartTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("span-no-end")},
			&tracepb.Span{StartTimeUnixNano: cutAt(2 * time.Second), EndTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("span-reversed")},
			&tracepb.Span{StartTimeUnixNano: cutAt(time.Second), EndTimeUnixNano: over, Attributes: cutNamed("span-overflow")},
			&tracepb.Span{StartTimeUnixNano: cutAt(time.Second), EndTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("span-old-event"),
				Events: []*tracepb.Span_Event{{TimeUnixNano: cutAt(-time.Second), Attributes: cutNamed("event-old")}}},
			&tracepb.Span{StartTimeUnixNano: cutAt(time.Second), EndTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("span-untimed-event"),
				Events: []*tracepb.Span_Event{{Attributes: cutNamed("event-untimed")}}},
			&tracepb.Span{StartTimeUnixNano: cutAt(time.Second), EndTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("span-overflow-event"),
				Events: []*tracepb.Span_Event{{TimeUnixNano: over, Attributes: cutNamed("event-overflow")}}},
			&tracepb.Span{StartTimeUnixNano: cutAt(time.Second), EndTimeUnixNano: cutAt(time.Second), Attributes: cutNamed("span-nil-event"),
				Events: []*tracepb.Span_Event{nil}},
		), 9, []string{"span-after"}},
		{"sums", cutMetricsOf(&metricspb.Metric{Name: "sum", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
			DataPoints: []*metricspb.NumberDataPoint{
				cutPoint("delta-after", cutAt(0), cutAt(time.Second), cutExemplar("ex-old", cutAt(-time.Second)), cutExemplar("ex-untimed", 0), nil, cutExemplar("ex-new", cutAt(time.Second))),
				cutPoint("delta-straddling", cutAt(-time.Second), cutAt(time.Second)),
				cutPoint("delta-no-start", 0, cutAt(time.Second)),
				cutPoint("delta-reversed", cutAt(2*time.Second), cutAt(time.Second)),
			}}}}), 3, []string{"delta-after", "ex-new"}},
		{"cumulative", cutMetricsOf(&metricspb.Metric{Name: "cum", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
			DataPoints: []*metricspb.NumberDataPoint{
				cutPoint("cum-started-before", cutAt(-time.Hour), cutAt(time.Second)),
				cutPoint("cum-after", cutAt(0), cutAt(time.Second)),
			}}}}), 1, []string{"cum-after"}},
		{"gauges", cutMetricsOf(&metricspb.Metric{Name: "gauge", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
			DataPoints: []*metricspb.NumberDataPoint{
				cutPoint("gauge-old-start", cutAt(-time.Hour), cutAt(time.Second), cutExemplar("gex-old", cutAt(-time.Second))),
				cutPoint("gauge-no-start", 0, cutAt(time.Second)),
				cutPoint("gauge-before", 0, cutAt(-1)),
				cutPoint("gauge-reversed", cutAt(2*time.Second), cutAt(time.Second)),
				cutPoint("gauge-overflow-start", over, cutAt(time.Second)),
				cutPoint("gauge-untimed", 0, 0),
			}}}}), 4, []string{"gauge-no-start", "gauge-old-start"}},
		{"histograms", cutMetricsOf(
			&metricspb.Metric{Name: "h", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{DataPoints: []*metricspb.HistogramDataPoint{
				{StartTimeUnixNano: cutAt(0), TimeUnixNano: cutAt(time.Second), Attributes: cutNamed("hist-after"), Exemplars: []*metricspb.Exemplar{cutExemplar("hex-old", cutAt(-1))}},
				{StartTimeUnixNano: cutAt(-1), TimeUnixNano: cutAt(time.Second), Attributes: cutNamed("hist-before")},
			}}}},
			&metricspb.Metric{Name: "e", Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{DataPoints: []*metricspb.ExponentialHistogramDataPoint{
				{StartTimeUnixNano: cutAt(0), TimeUnixNano: cutAt(time.Second), Attributes: cutNamed("exp-after")},
				{StartTimeUnixNano: 0, TimeUnixNano: cutAt(time.Second), Attributes: cutNamed("exp-no-start")},
			}}}},
			&metricspb.Metric{Name: "s", Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: []*metricspb.SummaryDataPoint{
				{StartTimeUnixNano: cutAt(0), TimeUnixNano: cutAt(time.Second), Attributes: cutNamed("summary-after")},
				{StartTimeUnixNano: 0, TimeUnixNano: cutAt(time.Second), Attributes: cutNamed("summary-no-start")},
			}}}},
			&metricspb.Metric{Name: "empty"},
			nil,
		), 3, []string{"exp-after", "hist-after", "summary-after"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if n := dropBeforeLane(c.msg, cut); n != c.dropped {
				t.Errorf("dropped %d, want %d", n, c.dropped)
			}
			if got := keptNames(c.msg); !slices.Equal(got, c.kept) {
				t.Errorf("kept %v, want %v", got, c.kept)
			}
		})
	}
}

func TestDropBeforeLaneWithNoCutoffChangesNothing(t *testing.T) {
	t.Parallel()
	msg := cutLogsOf(&logspb.LogRecord{Attributes: cutNamed("untimed")})
	if n := dropBeforeLane(msg, time.Time{}); n != 0 || len(keptNames(msg)) != 1 {
		t.Fatalf("with no cutoff dropped %d and kept %v", n, keptNames(msg))
	}
}

func TestDropBeforeLanePrunesEmptiedWrappersWithoutCountingThem(t *testing.T) {
	t.Parallel()
	msg := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{nil, {ScopeLogs: []*logspb.ScopeLogs{nil, {}}},
		{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{TimeUnixNano: cutAt(-1)}}}}}}}
	if n := dropBeforeLane(msg, cut); n != 1 || len(msg.ResourceLogs) != 0 {
		t.Fatalf("dropped %d, left %d resources; want 1 and none", n, len(msg.ResourceLogs))
	}
}

type laneSignIn struct {
	testSignIn
}

func (s *laneSignIn) to(account string, gen uint64) {
	s.mu.Lock()
	s.account, s.written, s.gen = account, account, gen
	s.mu.Unlock()
}

type fenced struct {
	r     *Relay
	srv   *httptest.Server
	u     *signInUpstream
	file  string
	warns *warnings
	stop  func()
}

type warnings struct {
	mu  sync.Mutex
	got []string
}

func (w *warnings) add(f string, a ...any) {
	w.mu.Lock()
	w.got = append(w.got, fmt.Sprintf(f, a...))
	w.mu.Unlock()
}

func (w *warnings) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.got...)
}

func fencedRelay(t *testing.T, signIn SignIn, stateDir string, mod ...func(*Options)) *fenced {
	t.Helper()
	u := newSignInUpstream(t)
	w := &warnings{}
	o := Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, SignIn: signIn, Profile: "default",
		LaneFile: filepath.Join(stateDir, LaneFileName), Warnf: w.add,
		Lookup: func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
		Resolve: func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: u.srv.URL, IncludePrompts: true, IncludeToolContent: true}, nil
		}}
	for _, m := range mod {
		m(&o)
	}
	r := newRelay(o)
	r.unreadableRetry = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	srv := httptest.NewServer(r.Handler())
	f := &fenced{r: r, srv: srv, u: u, file: o.LaneFile, warns: w}
	var once sync.Once
	f.stop = func() { once.Do(func() { srv.Close(); cancel(); <-done }) }
	t.Cleanup(f.stop)
	return f
}

func timedLog(session, body string, t time.Time) []byte {
	b, _ := proto.Marshal(cutLogsOf(&logspb.LogRecord{TimeUnixNano: uint64(t.UnixNano()), Attributes: []*commonpb.KeyValue{kv("session.id", session)},
		Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}}}))
	return b
}

func (f *fenced) sent(marker string) []string {
	f.u.mu.Lock()
	defer f.u.mu.Unlock()
	var out []string
	for i, body := range f.u.sent {
		if bytes.Contains(body, []byte(marker)) {
			out = append(out, f.u.got[i])
		}
	}
	return out
}

func savedLane(t *testing.T, file string) persistedLane {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var l persistedLane
	if err := json.Unmarshal(data, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestAFencedRelayDropsAnEarlierLanesRecordsAfterASwitch(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, t.TempDir())
	underA := time.Now()
	post(t, f.srv, "/v1/logs", timedLog("s", "A-LIVE", underA), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return len(f.sent("A-LIVE")) == 1 })
	signIn.to(accountB, 2)
	post(t, f.srv, "/v1/logs", timedLog("s", "A-BUFFERED", underA), "application/x-protobuf", token, false)
	post(t, f.srv, "/v1/logs", timedLog("s", "B-LIVE", time.Now()), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return len(f.sent("B-LIVE")) == 1 })
	if got := f.sent("B-LIVE"); got[0] != "Bearer token-"+accountB+" p1" {
		t.Fatalf("B's record went %q", got[0])
	}
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.before_lane.logs"] == 1 && c["received.logs"] == 3 })
	if got := f.sent("A-BUFFERED"); len(got) != 0 {
		t.Fatalf("A's buffered record went %v", got)
	}
	if l := savedLane(t, f.file); l.Account != accountB || l.Generation != 2 || l.Profile != "default" || l.Since.Before(underA) {
		t.Fatalf("relay-lane.json %+v", l)
	}
}

func TestEveryAllDroppedExportIsStillAnsweredOK(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, t.TempDir())
	old := time.Now().Add(-time.Hour)
	for _, c := range []struct{ ct, wantType, wantBody string }{
		{"application/x-protobuf", "application/x-protobuf", ""},
		{"application/json", "application/json", "{}"},
	} {
		var body []byte
		if c.ct == "application/json" {
			body = []byte(fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"%d"}]}]}]}`, old.UnixNano()))
		} else {
			body = timedLog("s", "old", old)
		}
		req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/v1/logs", bytes.NewReader(body))
		req.Header.Set("Content-Type", c.ct)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := f.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		_, _ = got.ReadFrom(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != c.wantType || got.String() != c.wantBody {
			t.Errorf("%s: %d %q %q", c.ct, resp.StatusCode, resp.Header.Get("Content-Type"), got.String())
		}
	}
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.before_lane.logs"] == 2 })
}

func TestAPartJudgedBeforeASwitchNeverBindsUnderTheNewLane(t *testing.T) {
	for _, path := range [][]struct {
		account string
		gen     uint64
	}{
		{{accountB, 2}},
		{{accountB, 2}, {accountA, 3}},
		{{sendas.NoPersonLane, 5}},
	} {
		t.Run(fmt.Sprint(path), func(t *testing.T) {
			t.Parallel()
			signIn := &laneSignIn{}
			start := accountA
			if path[0].account == sendas.NoPersonLane {
				start = sendas.NoPersonLane
			}
			signIn.to(start, 1)
			f := fencedRelay(t, signIn, t.TempDir(), func(o *Options) {
				o.Resolve = func(claim.Claim) (Policy, error) { return Policy{Endpoint: "http://127.0.0.1:1", Key: "k"}, nil }
			})
			var once sync.Once
			f.r.testAfterJudge = func() {
				once.Do(func() {
					for _, step := range path {
						signIn.to(step.account, step.gen)
						f.r.observeLane()
					}
				})
			}
			post(t, f.srv, "/v1/logs", timedLog("s", "JUDGED-UNDER-A", time.Now()), "application/x-protobuf", token, false)
			waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.before_lane.logs"] == 1 })
			if n := queuedIn(f.r); n != 0 {
				t.Fatalf("the outbox holds %d parts bound across the switch", n)
			}
		})
	}
}

func TestAnUnreadableSignInAtBindingHoldsThePart(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, t.TempDir())
	var once sync.Once
	f.r.testAfterJudge = func() { once.Do(func() { signIn.to(sendas.AccountUnreadable, 1) }) }
	post(t, f.srv, "/v1/logs", timedLog("s", "UNCERTAIN", time.Now()), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return f.r.Holding() })
	if got := f.sent("UNCERTAIN"); len(got) != 0 {
		t.Fatalf("a part bound while the sign-in was unreadable: %v", got)
	}
	signIn.to(accountA, 1)
	f.r.sweep()
	waitFor(t, func() bool { return len(f.sent("UNCERTAIN")) == 1 })
}

func TestASweepDropsHeldPartsOfAnEarlierLane(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	var mu sync.Mutex
	claimed := false
	f := fencedRelay(t, signIn, t.TempDir(), func(o *Options) {
		o.Lookup = func(string, time.Time) (claim.Claim, bool) {
			mu.Lock()
			defer mu.Unlock()
			return claim.Claim{ProjectID: "p1"}, claimed
		}
	})
	post(t, f.srv, "/v1/logs", timedLog("s", "HELD-UNDER-A", time.Now()), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return f.r.Holding() })
	signIn.to(accountB, 2)
	mu.Lock()
	claimed = true
	mu.Unlock()
	f.r.sweep()
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.before_lane.logs"] == 1 })
	if f.r.Holding() || len(f.sent("HELD-UNDER-A")) != 0 {
		t.Fatal("A's held part survived the switch")
	}
}

func TestShutdownObservesASwitchBeforeReleasingHolds(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	var mu sync.Mutex
	claimed := false
	f := fencedRelay(t, signIn, t.TempDir(), func(o *Options) {
		o.Lookup = func(string, time.Time) (claim.Claim, bool) {
			mu.Lock()
			defer mu.Unlock()
			return claim.Claim{ProjectID: "p1"}, claimed
		}
	})
	post(t, f.srv, "/v1/logs", timedLog("s", "HELD-AT-EXIT", time.Now()), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return f.r.Holding() })
	signIn.to(accountB, 2)
	mu.Lock()
	claimed = true
	mu.Unlock()
	f.stop()
	if c := f.r.Stats().Snapshot().Counters; c["dropped.before_lane.logs"] != 1 || len(f.sent("HELD-AT-EXIT")) != 0 {
		t.Fatalf("shutdown released A's held part under B: counters %v", c)
	}
}

func TestALostExportNeverLearnsIntoTheActiveIndex(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, t.TempDir(), func(o *Options) { o.Router = &stubRouter{active: true} })
	before := f.r.currentIndex()
	signIn.to("", 2)
	span := cutSpansOf(&tracepb.Span{TraceId: bytes.Repeat([]byte{7}, 16), StartTimeUnixNano: uint64(time.Now().UnixNano()),
		EndTimeUnixNano: uint64(time.Now().UnixNano()), Attributes: []*commonpb.KeyValue{kv("session.id", "lost")}})
	b, _ := proto.Marshal(span)
	post(t, f.srv, "/v1/traces", b, "application/x-protobuf", token, false)
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.signed_out.traces"] == 1 })
	signIn.to(accountB, 3)
	f.r.observeLane()
	after := f.r.currentIndex()
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	if len(before.traces) != 0 || len(after.traces) != 0 || before == after {
		t.Fatalf("a signed-out export learned a trace: before %v after %v (same index %v)", before.traces, after.traces, before == after)
	}
}

func TestASwitchStartsAFreshIndex(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, t.TempDir())
	f.r.learnTrace("t1", "s-a", false)
	f.r.learnProcess(4242, "s-a")
	signIn.to(accountB, 2)
	f.r.observeLane()
	idx := f.r.currentIndex()
	if s, _ := f.r.traceOfIn(idx, "t1"); s != "" {
		t.Fatalf("B's lane reads A's trace session %q", s)
	}
	if s, _ := f.r.exitedSessionIn(idx, 4242); s != "" {
		t.Fatalf("B's lane reads A's process session %q", s)
	}
}

func TestAnUnwritableStateDirFailsClosed(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX permissions")
	}
	t.Parallel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, dir)
	for range 3 {
		post(t, f.srv, "/v1/logs", timedLog("s", "UNSAVED", time.Now()), "application/x-protobuf", token, false)
	}
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.unreadable.logs"] == 3 })
	if got := f.sent("UNSAVED"); len(got) != 0 {
		t.Fatalf("sent %v with no saved lane", got)
	}
	if w := f.warns.all(); len(w) != 1 || !strings.Contains(w[0], "cannot save") {
		t.Fatalf("warnings %q, want one", w)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.r.observeLane()
	post(t, f.srv, "/v1/logs", timedLog("s", "SAVED", time.Now()), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return len(f.sent("SAVED")) == 1 })
	if l := savedLane(t, f.file); l.Account != accountA {
		t.Fatalf("relay-lane.json %+v", l)
	}
}

func TestAClockStepBackKeepsTheSavedCutoffAndWarns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	future := time.Now().Add(time.Hour).UTC()
	data, _ := json.Marshal(persistedLane{Profile: "default", Account: accountA, Generation: 1, Since: future})
	if err := os.WriteFile(filepath.Join(dir, LaneFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, dir)
	post(t, f.srv, "/v1/logs", timedLog("s", "BEFORE-SAVED-CUTOFF", time.Now()), "application/x-protobuf", token, false)
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.before_lane.logs"] == 1 })
	if l := savedLane(t, f.file); !l.Since.Equal(future) {
		t.Fatalf("the cutoff moved from %v to %v", future, l.Since)
	}
	w := f.warns.all()
	if len(w) != 1 || !strings.Contains(w[0], future.Format(time.RFC3339)) || !strings.Contains(w[0], "terma teardown") || !strings.Contains(w[0], LaneFileName) {
		t.Fatalf("warnings %q, want one naming when collection resumes and how to recover", w)
	}
}

func TestAMissingLaneFileStartsAtTheRelayTokensAge(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, c := range map[string]struct {
		mtime time.Time
		want  func(l persistedLane) bool
	}{
		"older token":  {now.Add(-6 * time.Hour).Truncate(time.Second), func(l persistedLane) bool { return l.Since.Equal(now.Add(-6 * time.Hour).Truncate(time.Second).UTC()) }},
		"future token": {now.Add(6 * time.Hour), func(l persistedLane) bool { return !l.Since.Before(now) && l.Since.Before(now.Add(time.Minute)) }},
		"no token":     {time.Time{}, func(l persistedLane) bool { return !l.Since.Before(now) && l.Since.Before(now.Add(time.Minute)) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tokenFile := filepath.Join(dir, "token")
			if !c.mtime.IsZero() {
				if err := os.WriteFile(tokenFile, []byte("t\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(tokenFile, c.mtime, c.mtime); err != nil {
					t.Fatal(err)
				}
			}
			signIn := &laneSignIn{}
			signIn.to(accountA, 1)
			f := fencedRelay(t, signIn, dir, func(o *Options) { o.TokenFile = tokenFile })
			if l := savedLane(t, f.file); !c.want(l) {
				t.Fatalf("since %v for token mtime %v", l.Since, c.mtime)
			}
		})
	}
}

func TestAProfileSwitchAdvancesTheCutoff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour).UTC()
	data, _ := json.Marshal(persistedLane{Profile: "default", Account: accountA, Generation: 1, Since: old})
	if err := os.WriteFile(filepath.Join(dir, LaneFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, dir, func(o *Options) { o.Profile = "work" })
	if l := savedLane(t, f.file); l.Profile != "work" || !l.Since.After(old) {
		t.Fatalf("relay-lane.json %+v after starting on another profile", l)
	}
	post(t, f.srv, "/v1/logs", timedLog("s", "BUFFERED-ON-DEFAULT", old.Add(time.Minute)), "application/x-protobuf", token, false)
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.before_lane.logs"] == 1 })
}

func TestARestartOnTheSameLaneKeepsItsCutoff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	first := fencedRelay(t, signIn, dir)
	saved := savedLane(t, first.file)
	first.stop()
	second := fencedRelay(t, signIn, dir)
	if again := savedLane(t, second.file); !again.Since.Equal(saved.Since) {
		t.Fatalf("a restart moved the cutoff from %v to %v", saved.Since, again.Since)
	}
}

func TestAnUnfencedRelayKeepsNoCutoff(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	r, srv := laneRelay(t, u, &testSignIn{account: accountA}, "", time.Second)
	post(t, srv, "/v1/logs", timedLog("s", "OLD", time.Now().Add(-24*time.Hour)), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return len(u.requests()) == 1 })
	if c := r.Stats().Snapshot().Counters; c["dropped.before_lane.logs"] != 0 {
		t.Fatalf("counters %v", c)
	}
	noSignIn := newRelay(Options{Dir: t.TempDir(), LaneFile: filepath.Join(t.TempDir(), LaneFileName)})
	if lane, gen, _ := noSignIn.lanes.snapshot(); lane != sendas.NoPersonLane || gen != 0 {
		t.Fatalf("with no sign-in the lane is %q %d", lane, gen)
	}
}

func TestLaneStateMachineNeverLetsAnEarlierLaneIn(t *testing.T) {
	t.Parallel()
	type step struct {
		account string
		gen     uint64
		restart bool
	}
	seqs := [][]step{
		{{accountA, 1, false}, {accountB, 2, false}, {accountA, 3, false}},
		{{accountA, 1, false}, {"", 2, false}, {accountA, 3, false}},
		{{accountA, 1, false}, {accountB, 2, true}, {accountB, 2, true}},
		{{sendas.NoPersonLane, 1, false}, {sendas.NoPersonLane, 2, false}, {accountA, 3, true}},
		{{accountA, 1, false}, {accountA, 1, true}, {accountB, 2, false}},
	}
	for i, seq := range seqs {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			signIn := &laneSignIn{}
			signIn.to(seq[0].account, seq[0].gen)
			f := fencedRelay(t, signIn, dir)
			var lastStart time.Time
			lastLane := seq[0].account
			for j, s := range seq {
				signIn.to(s.account, s.gen)
				if s.restart {
					f.stop()
					f = fencedRelay(t, signIn, dir)
				}
				f.r.observeLane()
				if s.account == "" {
					continue
				}
				l := savedLane(t, f.file)
				if s.account != lastLane || j == 0 {
					if l.Since.Before(lastStart) {
						t.Fatalf("step %d: the cutoff went back from %v to %v", j, lastStart, l.Since)
					}
					lastStart = l.Since
				}
				lastLane = s.account
				marker := fmt.Sprintf("STALE-%d", j)
				post(t, f.srv, "/v1/logs", timedLog("s", marker, l.Since.Add(-time.Nanosecond)), "application/x-protobuf", token, false)
				if got := f.sent(marker); len(got) != 0 {
					t.Fatalf("step %d: a record made before the lane began went %v", j, got)
				}
				if f.r.staleLane(s.account, s.gen) {
					t.Fatalf("step %d: the active lane reads as stale", j)
				}
			}
		})
	}
}

func TestASweepDropsPinnedHoldsOfAnEarlierLane(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	router := &stubRouter{active: true, routeFn: func(rec Record) Routed {
		return Routed{Outcome: Hold, Why: WhyBlocked, Queued: Queued{Enrollment: "e1", Project: "p1", Account: rec.Account, Kind: "project", Session: rec.Session}}
	}}
	f := fencedRelay(t, signIn, t.TempDir(), func(o *Options) { o.Router = router })
	post(t, f.srv, "/v1/logs", timedLog("s", "PINNED-UNDER-A", time.Now()), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return f.r.Holding() })
	signIn.to(accountB, 2)
	signIn.to(accountA, 3)
	f.r.sweep()
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.before_lane.logs"] == 1 })
	if f.r.Holding() {
		t.Fatal("a pinned hold from A's first lane survived into A's next one")
	}
}

func TestAPinnedHoldReleasedAcrossASwitchIsDropped(t *testing.T) {
	t.Parallel()
	signIn := &laneSignIn{}
	signIn.to(accountA, 1)
	var mu sync.Mutex
	ready := false
	router := &stubRouter{active: true,
		routeFn: func(rec Record) Routed {
			return Routed{Outcome: Hold, Why: WhyBlocked, Queued: Queued{Enrollment: "e1", Project: "p1", Account: rec.Account, Kind: "project", Session: rec.Session}}
		},
		recheckFn: func(string, string) Rechecker {
			return stubRechecker{gen: 1, entryFn: func(Queued) Rechecked {
				mu.Lock()
				defer mu.Unlock()
				if ready {
					return Rechecked{Verdict: SendNow}
				}
				return Rechecked{Verdict: Wait, Why: WhyBlocked}
			}}
		},
		resolveFn: func(_, _, account string) (Policy, error) {
			return Policy{Endpoint: "http://127.0.0.1:1", Account: account}, nil
		},
	}
	f := fencedRelay(t, signIn, t.TempDir(), func(o *Options) { o.Router = router })
	post(t, f.srv, "/v1/logs", timedLog("s", "PINNED-THEN-READY", time.Now()), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return f.r.Holding() })
	var once sync.Once
	f.r.testAfterJudge = func() { once.Do(func() { signIn.to(accountA, 3) }) }
	mu.Lock()
	ready = true
	mu.Unlock()
	f.r.sweep()
	waitForCounters(t, f.r, func(c map[string]int) bool { return c["dropped.before_lane.logs"] == 1 })
	if c := f.r.Stats().Snapshot().Counters; c["released_after_hold"] != 0 {
		t.Fatalf("a pinned part released into the account's next lane: %v", c)
	}
}
