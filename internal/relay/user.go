package relay

import (
	"slices"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

var userSafeKeys = []string{semconv.TermaUserIDKey}

func nameUser(p *part, pol Policy) {
	_ = nameUserChanged(p, pol)
}

func nameUserChanged(p *part, pol Policy) bool {
	want := ""
	if pol.User != "" && p.account != "" && p.account == pol.UserAccount {
		want = pol.User
	}
	changed := false
	update := func(res *resourcepb.Resource) {
		if res == nil {
			return
		}
		if want == "" {
			n := len(res.Attributes)
			res.Attributes = slices.DeleteFunc(res.Attributes, func(kv *commonpb.KeyValue) bool { return kv.GetKey() == semconv.TermaUserIDKey })
			if len(res.Attributes) != n {
				changed = true
			}
			return
		}
		found := false
		out := res.Attributes[:0]
		for _, kv := range res.Attributes {
			if kv.GetKey() != semconv.TermaUserIDKey {
				out = append(out, kv)
				continue
			}
			if !found {
				found = true
				if !isCanonicalUserAttr(kv, want) {
					kv = &commonpb.KeyValue{Key: semconv.TermaUserIDKey, Value: strValue(want)}
					changed = true
				}
				out = append(out, kv)
			} else {
				changed = true
			}
		}
		if !found {
			out = append(out, &commonpb.KeyValue{Key: semconv.TermaUserIDKey, Value: strValue(want)})
			changed = true
		}
		res.Attributes = out
	}
	switch m := p.msg.(type) {
	case *logspb.LogsData:
		for _, rl := range m.GetResourceLogs() {
			update(rl.Resource)
		}
	case *tracepb.TracesData:
		for _, rs := range m.GetResourceSpans() {
			update(rs.Resource)
		}
	case *metricspb.MetricsData:
		for _, rm := range m.GetResourceMetrics() {
			update(rm.Resource)
		}
	}
	return changed
}

func isCanonicalUserAttr(kv *commonpb.KeyValue, want string) bool {
	return kv != nil &&
		kv.GetKeyStrindex() == 0 &&
		len(kv.ProtoReflect().GetUnknown()) == 0 &&
		kv.Value != nil &&
		len(kv.Value.ProtoReflect().GetUnknown()) == 0 &&
		kv.GetValue().GetStringValue() == want
}
