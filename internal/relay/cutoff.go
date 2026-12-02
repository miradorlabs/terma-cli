package relay

import (
	"slices"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func validAtOrAfter(ns uint64, cutoff time.Time) bool {
	t := unixTime(ns)
	return !t.IsZero() && !t.Before(cutoff)
}

func optionalAtOrAfter(ns uint64, cutoff time.Time) bool {
	return ns == 0 || validAtOrAfter(ns, cutoff)
}

func dropBeforeLane(msg proto.Message, cutoff time.Time) int {
	if cutoff.IsZero() {
		return 0
	}
	n := 0
	switch m := msg.(type) {
	case *logspb.LogsData:
		m.ResourceLogs = pruneNil(m.ResourceLogs, func(rl *logspb.ResourceLogs) bool {
			rl.ScopeLogs = pruneNil(rl.ScopeLogs, func(sl *logspb.ScopeLogs) bool {
				sl.LogRecords = keepCounted(sl.LogRecords, func(lr *logspb.LogRecord) bool { return logAfter(lr, cutoff) }, &n)
				return len(sl.LogRecords) > 0
			})
			return len(rl.ScopeLogs) > 0
		})
	case *tracepb.TracesData:
		m.ResourceSpans = pruneNil(m.ResourceSpans, func(rs *tracepb.ResourceSpans) bool {
			rs.ScopeSpans = pruneNil(rs.ScopeSpans, func(ss *tracepb.ScopeSpans) bool {
				ss.Spans = keepCounted(ss.Spans, func(sp *tracepb.Span) bool { return spanAfter(sp, cutoff) }, &n)
				return len(ss.Spans) > 0
			})
			return len(rs.ScopeSpans) > 0
		})
	case *metricspb.MetricsData:
		m.ResourceMetrics = pruneNil(m.ResourceMetrics, func(rm *metricspb.ResourceMetrics) bool {
			rm.ScopeMetrics = pruneNil(rm.ScopeMetrics, func(sm *metricspb.ScopeMetrics) bool {
				sm.Metrics = pruneNil(sm.Metrics, func(mt *metricspb.Metric) bool { return metricAfter(mt, cutoff, &n) })
				return len(sm.Metrics) > 0
			})
			return len(rm.ScopeMetrics) > 0
		})
	}
	return n
}

func pruneNil[T any, P interface{ *T }](items []P, keep func(P) bool) []P {
	return slices.DeleteFunc(items, func(it P) bool { return it == nil || !keep(it) })
}

func keepCounted[T any, P interface{ *T }](items []P, keep func(P) bool, n *int) []P {
	return slices.DeleteFunc(items, func(it P) bool {
		if it == nil {
			return true
		}
		if keep(it) {
			return false
		}
		*n++
		return true
	})
}

func logAfter(lr *logspb.LogRecord, cutoff time.Time) bool {
	if t := lr.GetTimeUnixNano(); t != 0 {
		return validAtOrAfter(t, cutoff) && optionalAtOrAfter(lr.GetObservedTimeUnixNano(), cutoff)
	}
	return validAtOrAfter(lr.GetObservedTimeUnixNano(), cutoff)
}

func spanAfter(sp *tracepb.Span, cutoff time.Time) bool {
	start, end := sp.GetStartTimeUnixNano(), sp.GetEndTimeUnixNano()
	if !validAtOrAfter(start, cutoff) || !validAtOrAfter(end, cutoff) || end < start {
		return false
	}
	for _, ev := range sp.GetEvents() {
		if ev == nil || !validAtOrAfter(ev.GetTimeUnixNano(), cutoff) {
			return false
		}
	}
	return true
}

func intervalAfter(p timedPoint, cutoff time.Time) bool {
	start, end := p.GetStartTimeUnixNano(), p.GetTimeUnixNano()
	return validAtOrAfter(start, cutoff) && validAtOrAfter(end, cutoff) && end >= start
}

func gaugeAfter(p timedPoint, cutoff time.Time) bool {
	start, end := p.GetStartTimeUnixNano(), p.GetTimeUnixNano()
	if !validAtOrAfter(end, cutoff) {
		return false
	}
	return start == 0 || !unixTime(start).IsZero() && start <= end
}

func pruneExemplars(ex []*metricspb.Exemplar, cutoff time.Time) []*metricspb.Exemplar {
	return slices.DeleteFunc(ex, func(e *metricspb.Exemplar) bool {
		return e == nil || !validAtOrAfter(e.GetTimeUnixNano(), cutoff)
	})
}

func metricAfter(mt *metricspb.Metric, cutoff time.Time, n *int) bool {
	switch d := mt.GetData().(type) {
	case *metricspb.Metric_Sum:
		if d.Sum == nil {
			return false
		}
		d.Sum.DataPoints = keepCounted(d.Sum.DataPoints, func(p *metricspb.NumberDataPoint) bool {
			if !intervalAfter(p, cutoff) {
				return false
			}
			p.Exemplars = pruneExemplars(p.Exemplars, cutoff)
			return true
		}, n)
		return len(d.Sum.DataPoints) > 0
	case *metricspb.Metric_Gauge:
		if d.Gauge == nil {
			return false
		}
		d.Gauge.DataPoints = keepCounted(d.Gauge.DataPoints, func(p *metricspb.NumberDataPoint) bool {
			if !gaugeAfter(p, cutoff) {
				return false
			}
			p.Exemplars = pruneExemplars(p.Exemplars, cutoff)
			return true
		}, n)
		return len(d.Gauge.DataPoints) > 0
	case *metricspb.Metric_Histogram:
		if d.Histogram == nil {
			return false
		}
		d.Histogram.DataPoints = keepCounted(d.Histogram.DataPoints, func(p *metricspb.HistogramDataPoint) bool {
			if !intervalAfter(p, cutoff) {
				return false
			}
			p.Exemplars = pruneExemplars(p.Exemplars, cutoff)
			return true
		}, n)
		return len(d.Histogram.DataPoints) > 0
	case *metricspb.Metric_ExponentialHistogram:
		if d.ExponentialHistogram == nil {
			return false
		}
		d.ExponentialHistogram.DataPoints = keepCounted(d.ExponentialHistogram.DataPoints, func(p *metricspb.ExponentialHistogramDataPoint) bool {
			if !intervalAfter(p, cutoff) {
				return false
			}
			p.Exemplars = pruneExemplars(p.Exemplars, cutoff)
			return true
		}, n)
		return len(d.ExponentialHistogram.DataPoints) > 0
	case *metricspb.Metric_Summary:
		if d.Summary == nil {
			return false
		}
		d.Summary.DataPoints = keepCounted(d.Summary.DataPoints, func(p *metricspb.SummaryDataPoint) bool { return intervalAfter(p, cutoff) }, n)
		return len(d.Summary.DataPoints) > 0
	}
	return false
}
