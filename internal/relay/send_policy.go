package relay

import (
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

type sendTally struct {
	withheld     int
	unclassified map[string]int
}

func (r *Relay) count(sig Signal, tl sendTally) {
	if tl.withheld > 0 {
		r.stats.add("withheld_at_send_records", tl.withheld)
	}
	for key, c := range tl.unclassified {
		r.stats.unclassified(key, c)
	}
}

func (r *Relay) withholdQueued(sig Signal, body []byte, pol Policy) ([]byte, sendTally) {
	return r.filterQueued(sig, body, pol, nil)
}

func (r *Relay) filterQueued(sig Signal, body []byte, pol Policy, project *projectRoute) ([]byte, sendTally) {
	restamp := project != nil
	if !restamp && pol.IncludePrompts && pol.IncludeToolContent && !pol.RequireClaim {
		return body, sendTally{}
	}
	var msg proto.Message
	switch sig {
	case Logs:
		msg = &logspb.LogsData{}
	case Traces:
		msg = &tracepb.TracesData{}
	default:
		msg = &metricspb.MetricsData{}
	}
	if proto.Unmarshal(body, msg) != nil {
		return nil, sendTally{}
	}
	p := &part{signal: sig, msg: msg}
	if pol.RequireClaim && hasCatchAll(p) {
		return nil, sendTally{}
	}
	tl := sendTally{unclassified: map[string]int{}}
	if !pol.IncludePrompts || !pol.IncludeToolContent {
		tl.withheld = r.rules.withhold(p, pol.IncludePrompts, pol.IncludeToolContent, tl.unclassified)
	}
	if restamp {
		p.account = project.account
		nameUser(p, pol)
	}
	if !restamp && tl.withheld == 0 && len(tl.unclassified) == 0 {
		return body, tl
	}
	out, err := proto.Marshal(msg)
	if err != nil {
		return nil, sendTally{}
	}
	return out, tl
}
