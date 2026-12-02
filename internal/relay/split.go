package relay

import (
	"encoding/hex"
	"math"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

type Signal string

const (
	Logs    Signal = "logs"
	Metrics Signal = "metrics"
	Traces  Signal = "traces"
)

type part struct {
	signal        Signal
	session       string
	msg           proto.Message
	records       int
	pid           int
	at            time.Time
	startAt       time.Time
	endAt         time.Time
	start         bool
	narrow        bool
	claimed       bool
	account, lost string
	arrived       time.Time
	gen           uint64
	idx           *laneIndex
}

func (ru *rules) sessionOf(scope string, attrs, resource []*commonpb.KeyValue) (string, bool) {
	for _, set := range [][]*commonpb.KeyValue{attrs, resource} {
		for _, key := range ru.sessionKeys {
			if key.Scope != "" && key.Scope != scope {
				continue
			}
			for _, kv := range set {
				if kv.GetKey() == key.Attr {
					if v := kv.GetValue().GetStringValue(); v != "" && (!key.RejectNumeric || !numeric(v)) {
						return v, key.Claimed
					}
				}
			}
		}
	}
	return "", false
}

func numeric(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func (ru *rules) splitLogs(req *logspb.LogsData, learn func(traceID, session string, claimed bool), known func(traceID string) (string, bool)) map[string]*part {
	out := map[string]*part{}
	for _, rl := range req.GetResourceLogs() {
		res := rl.GetResource().GetAttributes()
		for _, sl := range rl.GetScopeLogs() {
			bySession := map[string][]*logspb.LogRecord{}
			claimed := map[string]bool{}
			var order []string
			for _, lr := range sl.GetLogRecords() {
				s, c := ru.sessionOf(sl.GetScope().GetName(), lr.GetAttributes(), res)
				switch {
				case s != "" && len(lr.GetTraceId()) > 0:
					learn(hex.EncodeToString(lr.GetTraceId()), s, c)
				case s == "" && len(lr.GetTraceId()) > 0:
					id := hex.EncodeToString(lr.GetTraceId())
					if s, c = known(id); s == "" {
						s = tracePrefix + id
					}
				}
				if _, seen := bySession[s]; !seen {
					order = append(order, s)
				}
				bySession[s] = append(bySession[s], lr)
				claimed[s] = claimed[s] || c
			}
			for _, s := range order {
				p := out[s]
				if p == nil {
					p = &part{signal: Logs, session: s, msg: &logspb.LogsData{}}
					out[s] = p
				}
				p.claimed = p.claimed || claimed[s]
				m := p.msg.(*logspb.LogsData)
				m.ResourceLogs = append(m.ResourceLogs, &logspb.ResourceLogs{
					Resource:  cloneResource(rl.GetResource()),
					SchemaUrl: rl.GetSchemaUrl(),
					ScopeLogs: []*logspb.ScopeLogs{{Scope: sl.GetScope(), SchemaUrl: sl.GetSchemaUrl(), LogRecords: bySession[s]}},
				})
				p.records += len(bySession[s])
			}
		}
	}
	return out
}

const tracePrefix = "trace:"

func (ru *rules) splitTraces(req *tracepb.TracesData, learn func(traceID, session string, claimed bool), known func(traceID string) (string, bool)) map[string]*part {
	for _, rs := range req.GetResourceSpans() {
		res := rs.GetResource().GetAttributes()
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				if s, c := ru.sessionOf(ss.GetScope().GetName(), sp.GetAttributes(), res); s != "" && len(sp.GetTraceId()) > 0 {
					learn(hex.EncodeToString(sp.GetTraceId()), s, c)
				}
			}
		}
	}
	out := map[string]*part{}
	for _, rs := range req.GetResourceSpans() {
		res := rs.GetResource().GetAttributes()
		for _, ss := range rs.GetScopeSpans() {
			bySession := map[string][]*tracepb.Span{}
			claimed := map[string]bool{}
			var order []string
			for _, sp := range ss.GetSpans() {
				s, c := ru.sessionOf(ss.GetScope().GetName(), sp.GetAttributes(), res)
				if s == "" && len(sp.GetTraceId()) > 0 {
					id := hex.EncodeToString(sp.GetTraceId())
					if s, c = known(id); s == "" {
						s = tracePrefix + id
					}
				}
				claimed[s] = claimed[s] || c
				if _, seen := bySession[s]; !seen {
					order = append(order, s)
				}
				bySession[s] = append(bySession[s], sp)
			}
			for _, s := range order {
				p := out[s]
				if p == nil {
					p = &part{signal: Traces, session: s, msg: &tracepb.TracesData{}}
					out[s] = p
				}
				p.claimed = p.claimed || claimed[s]
				m := p.msg.(*tracepb.TracesData)
				m.ResourceSpans = append(m.ResourceSpans, &tracepb.ResourceSpans{
					Resource:   cloneResource(rs.GetResource()),
					SchemaUrl:  rs.GetSchemaUrl(),
					ScopeSpans: []*tracepb.ScopeSpans{{Scope: ss.GetScope(), SchemaUrl: ss.GetSchemaUrl(), Spans: bySession[s]}},
				})
				p.records += len(bySession[s])
			}
		}
	}
	return out
}

func (ru *rules) splitMetrics(req *metricspb.MetricsData) map[string]*part {
	out := map[string]*part{}
	for _, rm := range req.GetResourceMetrics() {
		res := rm.GetResource().GetAttributes()
		for _, sm := range rm.GetScopeMetrics() {
			bySession := map[string][]*metricspb.Metric{}
			counts := map[string]int{}
			claimed := map[string]bool{}
			var order []string
			for _, m := range sm.GetMetrics() {
				for s, piece := range ru.splitMetric(sm.GetScope().GetName(), m, res) {
					if _, seen := bySession[s]; !seen {
						order = append(order, s)
					}
					bySession[s] = append(bySession[s], piece.metric)
					counts[s] += piece.points
					claimed[s] = claimed[s] || piece.claimed
				}
			}
			for _, s := range order {
				p := out[s]
				if p == nil {
					p = &part{signal: Metrics, session: s, msg: &metricspb.MetricsData{}}
					out[s] = p
				}
				p.claimed = p.claimed || claimed[s]
				m := p.msg.(*metricspb.MetricsData)
				m.ResourceMetrics = append(m.ResourceMetrics, &metricspb.ResourceMetrics{
					Resource:     cloneResource(rm.GetResource()),
					SchemaUrl:    rm.GetSchemaUrl(),
					ScopeMetrics: []*metricspb.ScopeMetrics{{Scope: sm.GetScope(), SchemaUrl: sm.GetSchemaUrl(), Metrics: bySession[s]}},
				})
				p.records += counts[s]
			}
		}
	}
	return out
}

type metricPiece struct {
	metric  *metricspb.Metric
	points  int
	claimed bool
}

func (ru *rules) splitMetric(scope string, m *metricspb.Metric, res []*commonpb.KeyValue) map[string]metricPiece {
	out := map[string]metricPiece{}
	claimed := map[string]bool{}
	sessionOf := func(attrs []*commonpb.KeyValue) string {
		s, c := ru.sessionOf(scope, attrs, res)
		claimed[s] = claimed[s] || c
		return s
	}
	shell := func() *metricspb.Metric {
		return &metricspb.Metric{Name: m.GetName(), Description: m.GetDescription(), Unit: m.GetUnit(), Metadata: m.GetMetadata()}
	}
	switch d := m.GetData().(type) {
	case *metricspb.Metric_Sum:
		groups := map[string][]*metricspb.NumberDataPoint{}
		for _, dp := range d.Sum.GetDataPoints() {
			s := sessionOf(dp.GetAttributes())
			groups[s] = append(groups[s], dp)
		}
		for s, pts := range groups {
			c := shell()
			c.Data = &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: pts, AggregationTemporality: d.Sum.GetAggregationTemporality(), IsMonotonic: d.Sum.GetIsMonotonic()}}
			out[s] = metricPiece{c, len(pts), claimed[s]}
		}
	case *metricspb.Metric_Gauge:
		groups := map[string][]*metricspb.NumberDataPoint{}
		for _, dp := range d.Gauge.GetDataPoints() {
			s := sessionOf(dp.GetAttributes())
			groups[s] = append(groups[s], dp)
		}
		for s, pts := range groups {
			c := shell()
			c.Data = &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: pts}}
			out[s] = metricPiece{c, len(pts), claimed[s]}
		}
	case *metricspb.Metric_Histogram:
		groups := map[string][]*metricspb.HistogramDataPoint{}
		for _, dp := range d.Histogram.GetDataPoints() {
			s := sessionOf(dp.GetAttributes())
			groups[s] = append(groups[s], dp)
		}
		for s, pts := range groups {
			c := shell()
			c.Data = &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{DataPoints: pts, AggregationTemporality: d.Histogram.GetAggregationTemporality()}}
			out[s] = metricPiece{c, len(pts), claimed[s]}
		}
	case *metricspb.Metric_ExponentialHistogram:
		groups := map[string][]*metricspb.ExponentialHistogramDataPoint{}
		for _, dp := range d.ExponentialHistogram.GetDataPoints() {
			s := sessionOf(dp.GetAttributes())
			groups[s] = append(groups[s], dp)
		}
		for s, pts := range groups {
			c := shell()
			c.Data = &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{DataPoints: pts, AggregationTemporality: d.ExponentialHistogram.GetAggregationTemporality()}}
			out[s] = metricPiece{c, len(pts), claimed[s]}
		}
	case *metricspb.Metric_Summary:
		groups := map[string][]*metricspb.SummaryDataPoint{}
		for _, dp := range d.Summary.GetDataPoints() {
			s := sessionOf(dp.GetAttributes())
			groups[s] = append(groups[s], dp)
		}
		for s, pts := range groups {
			c := shell()
			c.Data = &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: pts}}
			out[s] = metricPiece{c, len(pts), claimed[s]}
		}
	}
	return out
}

func cloneResource(r *resourcepb.Resource) *resourcepb.Resource {
	if r == nil {
		return &resourcepb.Resource{}
	}
	return proto.Clone(r).(*resourcepb.Resource)
}

func (ru *rules) conversationStart(p *part) bool {
	m, ok := p.msg.(*logspb.LogsData)
	if !ok {
		return false
	}
	for _, rl := range m.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			for _, lr := range sl.GetLogRecords() {
				for _, kv := range lr.GetAttributes() {
					if kv.GetKey() == "event.name" && contains(ru.startEvents, kv.GetValue().GetStringValue()) {
						return true
					}
				}
			}
		}
	}
	return false
}

type timeInterval struct{ start, end uint64 }

func makeInterval(a, b uint64) timeInterval {
	if a == 0 || b == 0 {
		v := max(a, b)
		return timeInterval{v, v}
	}
	return timeInterval{min(a, b), max(a, b)}
}
func unixTime(ns uint64) time.Time {
	if ns == 0 || ns > math.MaxInt64 {
		return time.Time{}
	}
	return time.Unix(0, int64(ns))
}
func earliest(msg proto.Message) time.Time {
	var first uint64
	see := func(t uint64) {
		if t != 0 && (first == 0 || t < first) {
			first = t
		}
	}
	switch m := msg.(type) {
	case *logspb.LogsData:
		for _, rl := range m.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					if t := lr.GetTimeUnixNano(); t != 0 {
						see(t)
					} else {
						see(lr.GetObservedTimeUnixNano())
					}
				}
			}
		}
	case *tracepb.TracesData:
		for _, rs := range m.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				for _, sp := range ss.GetSpans() {
					see(sp.GetStartTimeUnixNano())
				}
			}
		}
	case *metricspb.MetricsData:
		for _, rm := range m.GetResourceMetrics() {
			for _, sm := range rm.GetScopeMetrics() {
				for _, mt := range sm.GetMetrics() {
					eachPointInterval(mt, func(iv timeInterval) { see(iv.end) })
				}
			}
		}
	}
	return unixTime(first)
}

func intervalOf(msg proto.Message) (time.Time, time.Time) {
	var first, last uint64
	see := func(iv timeInterval) {
		if iv.start != 0 && (first == 0 || iv.start < first) {
			first = iv.start
		}
		last = max(last, iv.end)
	}
	switch m := msg.(type) {
	case *logspb.LogsData:
		for _, rl := range m.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					see(makeInterval(lr.GetTimeUnixNano(), lr.GetObservedTimeUnixNano()))
				}
			}
		}
	case *tracepb.TracesData:
		for _, rs := range m.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				for _, sp := range ss.GetSpans() {
					see(makeInterval(sp.GetStartTimeUnixNano(), sp.GetEndTimeUnixNano()))
				}
			}
		}
	case *metricspb.MetricsData:
		for _, rm := range m.GetResourceMetrics() {
			for _, sm := range rm.GetScopeMetrics() {
				for _, mt := range sm.GetMetrics() {
					eachPointInterval(mt, see)
				}
			}
		}
	}
	return unixTime(first), unixTime(last)
}
