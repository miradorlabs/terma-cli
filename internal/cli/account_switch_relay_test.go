package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

type switchRig struct {
	t      *testing.T
	f      *fakeAuth
	ingest *recordingIngest
	token  string
	r      *relay.Relay
	srv    *httptest.Server
	stop   func()
}

func newSwitchRig(t *testing.T) *switchRig {
	t.Helper()
	f, ingest := pairingSandbox(t)
	selectPolicy(t, config.Policy{Mode: config.ModeGlobal, IncludePrompts: true, IncludeToolContent: true,
		TeamID: acmeWeb, OrganizationID: orgA().ID, AuthURL: f.srv.URL, Revision: 1, FetchedAt: time.Now()})
	rig := &switchRig{t: t, f: f, ingest: ingest}
	rig.mintToken()
	return rig
}

func (rig *switchRig) mintToken() {
	rig.t.Helper()
	if _, err := daemon.Dir(testApp.stateDir); err != nil {
		rig.t.Fatal(err)
	}
	token, err := testApp.ensureRelayToken()
	if err != nil {
		rig.t.Fatal(err)
	}
	rig.token = token
}

func (rig *switchRig) start() {
	rig.t.Helper()
	cfg, err := testApp.loadConfig()
	if err != nil {
		rig.t.Fatal(err)
	}
	daemon.Prepare(cfg)
	deps := testApp.relayDeps()
	engine := deps.Engine(context.Background(), testApp.stateDir, cfg, daemon.Settings{Hold: time.Minute}, nil)
	_, onRelay := daemon.BindTeams(deps, cfg, &engine)
	engine.Token = rig.token
	r := newTestRelay(engine)
	onRelay(r)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	srv := httptest.NewServer(r.Handler())
	stopped := false
	rig.r, rig.srv = r, srv
	rig.stop = func() {
		if stopped {
			return
		}
		stopped = true
		srv.Close()
		cancel()
		<-done
	}
	rig.t.Cleanup(rig.stop)
}

func (rig *switchRig) switchTo(user string, org organization, team string) {
	rig.t.Helper()
	cfg, err := testApp.loadConfig()
	if err != nil {
		rig.t.Fatal(err)
	}
	if err := testApp.storeLogin(context.Background(), cfg, storedSessionOf(rig.f, user), nil); err != nil {
		rig.t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		if p.OrganizationID != org.ID {
			p.Team, p.TeamName = "", ""
		}
		p.OrganizationID, p.OrganizationName = org.ID, org.Name
	}); err != nil {
		rig.t.Fatal(err)
	}
	selectPolicy(rig.t, config.Policy{Mode: config.ModeGlobal, IncludePrompts: true, IncludeToolContent: true,
		TeamID: team, OrganizationID: org.ID, AuthURL: rig.f.srv.URL, Revision: 1, FetchedAt: time.Now()})
}

func (rig *switchRig) post(signal string, msg proto.Message, token string) int {
	rig.t.Helper()
	body, err := proto.Marshal(msg)
	if err != nil {
		rig.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, rig.srv.URL+"/v1/"+signal, bytes.NewReader(body))
	if err != nil {
		rig.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		rig.t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func (rig *switchRig) counters() map[string]int { return rig.r.Stats().Snapshot().Counters }

func (rig *switchRig) waitForBody(marker, bearer string) {
	rig.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, req := range rig.ingest.snapshot() {
			if bytes.Contains(req.body, []byte(marker)) {
				if req.auth != bearer {
					rig.t.Fatalf("%s went with %q, want %q", marker, req.auth, bearer)
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	rig.t.Fatalf("%s never reached the ingest; counters %v", marker, rig.counters())
}

func (rig *switchRig) settle() {
	rig.t.Helper()
	time.Sleep(1500 * time.Millisecond)
}

func (rig *switchRig) leaked(markers ...string) []string {
	var out []string
	for _, req := range rig.ingest.snapshot() {
		for _, m := range markers {
			if bytes.Contains(req.body, []byte(m)) {
				out = append(out, m+" under "+req.auth)
			}
		}
	}
	return out
}

func (h *recordingIngest) snapshot() []otlpRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]otlpRequest(nil), h.requests...)
}

func ns(t time.Time) uint64 { return uint64(t.UnixNano()) }

func sessionAttr(session string) []*commonpb.KeyValue {
	return []*commonpb.KeyValue{{Key: "session.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: session}}}}
}

func switchLogs(session string, records ...*logspb.LogRecord) *logspb.LogsData {
	for _, lr := range records {
		lr.Attributes = append(lr.Attributes, sessionAttr(session)...)
	}
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: records}}}}}
}

func markedLog(marker string, at time.Time) *logspb.LogRecord {
	return &logspb.LogRecord{TimeUnixNano: ns(at), ObservedTimeUnixNano: ns(at),
		Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: marker}}}
}

func switchSpans(session string, spans ...*tracepb.Span) *tracepb.TracesData {
	for i, sp := range spans {
		sp.TraceId = bytes.Repeat([]byte{byte(i + 1)}, 16)
		sp.SpanId = bytes.Repeat([]byte{byte(i + 1)}, 8)
		sp.Attributes = append(sp.Attributes, sessionAttr(session)...)
	}
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}}}}}
}

func switchMetric(session, name string, temporality metricspb.AggregationTemporality, start, end time.Time) *metricspb.MetricsData {
	return &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
		Name: name,
		Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{AggregationTemporality: temporality, IsMonotonic: true, DataPoints: []*metricspb.NumberDataPoint{{
			StartTimeUnixNano: ns(start), TimeUnixNano: ns(end), Attributes: sessionAttr(session),
			Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1},
		}}}},
	}}}}}}}
}

const (
	deltaTemporality      = metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA
	cumulativeTemporality = metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE
)

func (rig *switchRig) flushBufferedA(token string, before time.Time) {
	rig.t.Helper()
	now := time.Now()
	for _, c := range []struct {
		signal string
		msg    proto.Message
	}{
		{"logs", switchLogs("s-open-a", markedLog("A-BUFFERED-LOG", before))},
		{"traces", switchSpans("s-open-a",
			&tracepb.Span{Name: "A-BUFFERED-LONG-SPAN", StartTimeUnixNano: ns(before), EndTimeUnixNano: ns(now)},
			&tracepb.Span{Name: "A-BUFFERED-UNTIMED-EVENT", StartTimeUnixNano: ns(now), EndTimeUnixNano: ns(now),
				Events: []*tracepb.Span_Event{{Name: "untimed"}}})},
		{"metrics", switchMetric("s-open-a", "A-BUFFERED-DELTA", deltaTemporality, before, now)},
		{"metrics", switchMetric("s-open-a", "A-BUFFERED-CUMULATIVE", cumulativeTemporality, before, now)},
	} {
		if code := rig.post(c.signal, c.msg, token); code != http.StatusOK {
			rig.t.Fatalf("buffered A %s answered %d, want 200 so the agent drains it", c.signal, code)
		}
	}
}

var bufferedAMarkers = []string{"A-BUFFERED-LOG", "A-BUFFERED-LONG-SPAN", "A-BUFFERED-UNTIMED-EVENT", "A-BUFFERED-DELTA", "A-BUFFERED-CUMULATIVE", "A-MIXED-OLD"}

func (rig *switchRig) flushMixed(token string, before time.Time) {
	rig.t.Helper()
	msg := switchLogs("s-open-a", markedLog("A-MIXED-OLD", before), markedLog("B-MIXED-NEW", time.Now()))
	if code := rig.post("logs", msg, token); code != http.StatusOK {
		rig.t.Fatalf("mixed batch answered %d", code)
	}
}

func (rig *switchRig) wantBeforeLane(logs, traces, metrics int) {
	rig.t.Helper()
	c := rig.counters()
	if c["dropped.before_lane.logs"] != logs || c["dropped.before_lane.traces"] != traces || c["dropped.before_lane.metrics"] != metrics {
		rig.t.Fatalf("before_lane drops logs %d traces %d metrics %d, want %d %d %d; counters %v",
			c["dropped.before_lane.logs"], c["dropped.before_lane.traces"], c["dropped.before_lane.metrics"], logs, traces, metrics, c)
	}
}

func readLaneFile(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testApp.stateDir, "relay-lane.json"))
	if err != nil {
		t.Fatalf("relay-lane.json: %v", err)
	}
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestADirectAccountSwitchDropsTelemetryBufferedUnderTheEarlierAccount(t *testing.T) {
	rig := newSwitchRig(t)
	rig.start()
	tokenA, tokenB := "Bearer "+fakeUserToken("u-1"), "Bearer "+fakeUserToken("u-2")
	underA := time.Now()
	rig.post("logs", switchLogs("s-open-a", markedLog("A-LIVE-LOG", underA)), rig.token)
	rig.waitForBody("A-LIVE-LOG", tokenA)

	rig.switchTo("u-2", orgB(), personalTeam())
	rig.flushBufferedA(rig.token, underA)
	rig.flushMixed(rig.token, underA)
	rig.post("logs", switchLogs("s-new-b", markedLog("B-LIVE-LOG", time.Now())), rig.token)
	rig.waitForBody("B-LIVE-LOG", tokenB)
	rig.waitForBody("B-MIXED-NEW", tokenB)
	rig.settle()
	if leaks := rig.leaked(bufferedAMarkers...); len(leaks) != 0 {
		t.Fatalf("records buffered under account A reached account B's lane: %v", leaks)
	}
	rig.wantBeforeLane(2, 2, 2)
	if l, err := relay.ReadOutboxLosses(filepath.Join(claim.Dir(testApp.stateDir), relay.OutboxDir)); err == nil && len(l.Counts) != 0 {
		t.Fatalf("losses.json %v: dropping stale records is not a loss", l.Counts)
	}

	saved := readLaneFile(t)
	rig.stop()
	rig.start()
	rig.flushBufferedA(rig.token, underA)
	rig.post("logs", switchLogs("s-new-b", markedLog("B-AFTER-RESTART", time.Now())), rig.token)
	rig.waitForBody("B-AFTER-RESTART", tokenB)
	rig.settle()
	if leaks := rig.leaked(bufferedAMarkers...); len(leaks) != 0 {
		t.Fatalf("after a relay restart, records buffered under account A reached account B: %v", leaks)
	}
	rig.wantBeforeLane(1, 2, 2)
	if again := readLaneFile(t); again["since"] != saved["since"] || again["generation"] != saved["generation"] {
		t.Fatalf("a restart moved the cutoff: %v, then %v", saved, again)
	}
}

func TestTeardownThenSetupUnderAnotherAccountDropsTheEarlierAccountsTelemetry(t *testing.T) {
	rig := newSwitchRig(t)
	rig.start()
	tokenA, tokenB := "Bearer "+fakeUserToken("u-1"), "Bearer "+fakeUserToken("u-2")
	underA := time.Now()
	rig.post("logs", switchLogs("s-open-a", markedLog("A-LIVE-LOG", underA)), rig.token)
	rig.waitForBody("A-LIVE-LOG", tokenA)
	relayTokenA := rig.token
	rig.stop()

	if err := testApp.undoSetup(context.Background(), io.Discard, true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	rig.switchTo("u-2", orgB(), personalTeam())
	rig.mintToken()
	if rig.token == relayTokenA {
		t.Fatal("setup under account B revived account A's relay token")
	}
	rig.start()
	if code := rig.post("logs", switchLogs("s-open-a", markedLog("A-OLD-TOKEN", underA)), relayTokenA); code != http.StatusUnauthorized {
		t.Fatalf("an export with account A's retired relay token answered %d, want 401", code)
	}
	rig.flushBufferedA(rig.token, underA)
	rig.flushMixed(rig.token, underA)
	rig.post("logs", switchLogs("s-new-b", markedLog("B-LIVE-LOG", time.Now())), rig.token)
	rig.waitForBody("B-LIVE-LOG", tokenB)
	rig.waitForBody("B-MIXED-NEW", tokenB)
	rig.settle()
	if leaks := rig.leaked(append(bufferedAMarkers, "A-OLD-TOKEN")...); len(leaks) != 0 {
		t.Fatalf("records buffered under account A reached account B after teardown and setup: %v", leaks)
	}
	rig.wantBeforeLane(2, 2, 2)
	if saved := readLaneFile(t); saved["account"] == "" {
		t.Fatalf("relay-lane.json %v names no account", saved)
	}
}

func TestTeardownThenSetupUnderTheSameAccountKeepsItsTelemetry(t *testing.T) {
	rig := newSwitchRig(t)
	rig.start()
	tokenA := "Bearer " + fakeUserToken("u-1")
	underA := time.Now()
	rig.post("logs", switchLogs("s-open-a", markedLog("A-LIVE-LOG", underA)), rig.token)
	rig.waitForBody("A-LIVE-LOG", tokenA)
	relayTokenA := rig.token
	rig.stop()
	before := readLaneFile(t)

	if err := testApp.undoSetup(context.Background(), io.Discard, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(testApp.stateDir, "relay-lane.json")); err != nil {
		t.Fatalf("teardown removed relay-lane.json: %v", err)
	}
	rig.switchTo("u-1", orgA(), acmeWeb)
	rig.mintToken()
	if rig.token != relayTokenA {
		t.Fatal("setup under the same account minted a new relay token")
	}
	rig.start()
	rig.post("logs", switchLogs("s-open-a", markedLog("A-BUFFERED-ACROSS-TEARDOWN", underA)), rig.token)
	rig.waitForBody("A-BUFFERED-ACROSS-TEARDOWN", tokenA)
	rig.wantBeforeLane(0, 0, 0)
	if after := readLaneFile(t); after["since"] != before["since"] || after["generation"] != before["generation"] {
		t.Fatalf("same-account teardown and setup moved the cutoff: %v, then %v", before, after)
	}
}

func TestAnUpgradeKeepsTelemetryFromAgentsOpenedBeforeIt(t *testing.T) {
	rig := newSwitchRig(t)
	old := time.Now().Add(-6 * time.Hour)
	if err := os.Chtimes(claim.TokenPath(testApp.stateDir), old, old); err != nil {
		t.Fatal(err)
	}
	rig.start()
	rig.post("logs", switchLogs("s-long-a", markedLog("A-LONG-LIVED", old.Add(time.Hour))), rig.token)
	rig.waitForBody("A-LONG-LIVED", "Bearer "+fakeUserToken("u-1"))
	rig.wantBeforeLane(0, 0, 0)
	fi, err := os.Stat(claim.TokenPath(testApp.stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if want := fi.ModTime().UTC().Format(time.RFC3339Nano); readLaneFile(t)["since"] != want {
		t.Fatalf("relay-lane.json since %v, want the relay token's age %s", readLaneFile(t)["since"], want)
	}
}

func TestACorruptLaneFileStartsTelemetryNowAndKeepsThatAcrossRestarts(t *testing.T) {
	rig := newSwitchRig(t)
	if err := os.WriteFile(filepath.Join(testApp.stateDir, "relay-lane.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeStart := time.Now()
	rig.start()
	rig.post("logs", switchLogs("s-a", markedLog("A-BEFORE-START", beforeStart.Add(-time.Second))), rig.token)
	rig.post("logs", switchLogs("s-a", markedLog("A-AFTER-START", time.Now())), rig.token)
	rig.waitForBody("A-AFTER-START", "Bearer "+fakeUserToken("u-1"))
	rig.settle()
	if leaks := rig.leaked("A-BEFORE-START"); len(leaks) != 0 {
		t.Fatalf("a corrupt relay-lane.json let older records through: %v", leaks)
	}
	saved := readLaneFile(t)
	rig.stop()
	rig.start()
	rig.post("logs", switchLogs("s-a", markedLog("A-AFTER-RESTART", time.Now())), rig.token)
	rig.waitForBody("A-AFTER-RESTART", "Bearer "+fakeUserToken("u-1"))
	if again := readLaneFile(t); again["since"] != saved["since"] {
		t.Fatalf("a restart moved the cutoff from %v to %v", saved["since"], again["since"])
	}
}

func TestConfigUseRoundTripLeavesTheRunningRelaysCutoff(t *testing.T) {
	rig := newSwitchRig(t)
	rig.start()
	underA := time.Now()
	rig.post("logs", switchLogs("s-a", markedLog("A-FIRST", underA)), rig.token)
	rig.waitForBody("A-FIRST", "Bearer "+fakeUserToken("u-1"))
	before := readLaneFile(t)
	for _, profile := range []string{"work", config.DefaultProfile} {
		cmd := testApp.newConfigUseCommand()
		cmd.SetArgs([]string{profile})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("config use %s: %v", profile, err)
		}
	}
	rig.post("logs", switchLogs("s-a", markedLog("A-AFTER-ROUND-TRIP", underA)), rig.token)
	rig.waitForBody("A-AFTER-ROUND-TRIP", "Bearer "+fakeUserToken("u-1"))
	rig.wantBeforeLane(0, 0, 0)
	if after := readLaneFile(t); after["since"] != before["since"] {
		t.Fatalf("config use round trip moved the cutoff from %v to %v", before["since"], after["since"])
	}
}
