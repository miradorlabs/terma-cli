package relay

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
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

const (
	whyNoTrace        = "no_session_trace"
	whyUnclaimed      = "unclaimed_expired"
	whyProcess        = "uncovered_process"
	whyNoKey          = "no_key"
	whyAmbiguous      = "ambiguous_process"
	whyProcessIdle    = "no_session_process"
	whyProcessRunning = "process_running"
	whyWidened        = "policy_widened"
	whyNotCollected   = "not_collected"
)

type attribution struct {
	how     string
	session string
}

func (r *Relay) decide(idx *laneIndex, key string, pid int, at time.Time, narrow, claimed bool, lane string) (claim.Claim, Policy, string, bool, attribution) {
	if c, global := r.catchAll(); global && !narrow && !claimed {
		pol, ok := r.resolve(c, lane)
		if !ok {
			return claim.Claim{}, Policy{}, whyNoKey, false, attribution{}
		}
		if !pol.RequireClaim {
			return c, pol, "", true, attribution{how: semconv.TermaRelayAttributionCatchAll}
		}
	}
	if p, ok := strings.CutPrefix(key, procPrefix); ok {
		n, _ := strconv.Atoi(p)
		if r.collectsNoneIn(idx, n, at) {
			return claim.Claim{}, Policy{}, whyNotCollected, false, attribution{}
		}
		return r.decideExited(idx, n, at, narrow, lane)
	}
	session := r.sessionForIn(idx, key)
	if session == "" {
		if pid != 0 {
			c, pol, why, ok, how := r.decideExited(idx, pid, at, narrow, lane)
			if ok {
				return c, pol, "", true, how
			}
			if why == whyNotCollected || why == whyNoKey {
				return claim.Claim{}, Policy{}, why, false, attribution{}
			}
		}
		return claim.Claim{}, Policy{}, whyNoTrace, false, attribution{}
	}
	c, pol, why, ok := r.decideClaimed(session, pid, at, narrow, lane)
	return c, pol, why, ok, attribution{}
}

func (r *Relay) decideClaimed(session string, pid int, at time.Time, narrow bool, lane string) (claim.Claim, Policy, string, bool) {
	c, ok := r.lookup(session)
	if !ok {
		return claim.Claim{}, Policy{}, whyUnclaimed, false
	}
	c, ok = c.At(pid, at)
	if !ok {
		return claim.Claim{}, Policy{}, whyProcess, false
	}
	if c.ProjectID == "" {
		return claim.Claim{}, Policy{}, whyNotCollected, false
	}
	pol, ok := r.resolve(c, lane)
	if !ok {
		return claim.Claim{}, Policy{}, whyNoKey, false
	}
	if narrow && !pol.RequireClaim {
		return claim.Claim{}, Policy{}, whyWidened, false
	}
	return c, pol, "", true
}

type verdict struct {
	c                     claim.Claim
	pol                   Policy
	how                   attribution
	q, pin                *Queued
	why, blocker, session string
	ok, final             bool
}

func (r *Relay) judge(key string, p *part) verdict {
	r.unfencedIndex(p)
	if r.projects() {
		return r.decideProjects(key, p)
	}
	c, pol, why, ok, how := r.decide(p.idx, key, p.pid, p.at, p.narrow, p.claimed, p.account)
	return verdict{c: c, pol: pol, why: why, ok: ok, how: how}
}
func (r *Relay) unfencedIndex(p *part) {
	if p.idx == nil && !r.fenced() {
		p.idx = r.currentIndex()
	}
}

func (r *Relay) route(p *part) {
	r.deliverMu.Lock()
	defer r.deliverMu.Unlock()
	if r.projects() && p.lost != "" {
		r.lose(p)
		return
	}
	if p.lost == "" && r.staleLane(p.account, p.gen) {
		r.stats.dropped(p.signal, "before_lane", p.records)
		return
	}
	for _, piece := range r.pieces(p.session, p) {
		r.routePiece(piece)
	}
}
func (r *Relay) routePiece(p *part) {
	if r.projects() && p.lost != "" {
		r.lose(p)
		return
	}
	v := r.judge(p.session, p)
	c, pol, why, ok, how := v.c, v.pol, v.why, v.ok, v.how
	if p.lost == "" && (ok || v.pin != nil) && why != whyNotCollected && !v.final {
		switch r.bindable(p) {
		case laneStale:
			r.stats.dropped(p.signal, "before_lane", p.records)
			return
		case laneUncertain:
			r.hold(p, true)
			return
		}
	}
	switch {
	case why == whyNotCollected || v.final:
		r.dropStats(p.signal, why, v.blocker, p.records)
	case p.lost != "" && ok:
		r.deliverAttributed(c, pol, p, how)
	case p.lost != "" && why == whyNoKey:
		r.lose(p)
	case p.lost != "":
		r.stats.dropped(p.signal, why, p.records)
	case ok && !r.hasHeld(p.session):
		r.deliver(v, p)
	case ok && v.q != nil:
		r.holdInto(p, false, &pinnedDest{q: *v.q, c: c, how: how})
	case v.pin != nil:
		r.holdInto(p, why == whyNoKey || why == string(WhyBlocked) || why == string(WhyNoState), &pinnedDest{*v.pin, c, how, why, v.blocker})
	default:
		r.hold(p, why == whyNoKey)
	}
}
func (r *Relay) deliver(v verdict, p *part) {
	if v.q == nil {
		r.deliverAttributed(v.c, v.pol, p, v.how)
	} else if r.dress(v.pol, p, v.q.Project, v.c, v.how) {
		for _, piece := range fit(p) {
			r.enqueueProject(*v.q, v.c.Tool, piece)
		}
	}
}

func (r *Relay) deliverAttributed(c claim.Claim, pol Policy, p *part, how attribution) {
	if pol.Unadmitted {
		r.stats.dropped(p.signal, "policy_repository", p.records)
		return
	}
	if !r.dress(pol, p, c.ProjectID, r.ranIn(c, p, how), how) {
		return
	}
	at := nonZeroTime(p.arrived, r.opts.Now())
	for _, piece := range fit(p) {
		r.enqueue(c, piece, at)
	}
}

func (r *Relay) dress(pol Policy, p *part, project string, ran claim.Claim, how attribution) bool {
	if pol.Signals != nil && !contains(pol.Signals, string(p.signal)) {
		r.stats.dropped(p.signal, "policy_signal", p.records)
		return false
	}
	if p.lost != "" {
		r.lose(p)
		return false
	}
	unclassified := map[string]int{}
	if n := r.rules.withhold(p, pol.IncludePrompts, pol.IncludeToolContent, unclassified); n > 0 {
		r.stats.add("withheld_content_records", n)
	}
	for key, n := range unclassified {
		r.stats.unclassified(key, n)
	}
	stamp(p, semconv.MiradorProjectIDKey, project)
	if r.opts.Version != "" {
		stamp(p, semconv.TermaVersionKey, r.opts.Version)
	}
	strip(p, append(guideKeys, semconv.TermaSessionHistoricalKey)...)
	r.stampGuide(p, how)
	home := ""
	if r.rules.homeRelative(p) {
		home = r.opts.HomeDir
	}
	stampCheckout(p, ran, pol.IncludeToolContent, home)
	stampParent(p, ran)
	nameUser(p, pol)
	if how.how != "" {
		stamp(p, semconv.TermaRelayAttributionKey, how.how)
		if how.session != "" {
			stamp(p, semconv.TermaRelaySessionIDKey, how.session)
		}
		r.stats.add("attributed_by_"+strings.ReplaceAll(how.how, "-", "_")+"."+string(p.signal), p.records)
	}
	return true
}

func (r *Relay) stampGuide(p *part, how attribution) {
	session := cmp.Or(how.session, r.sessionForIn(p.idx, p.session))
	if r.opts.Guides == nil || session == "" || strings.HasPrefix(session, procPrefix) {
		return
	}
	now := r.opts.Now()
	guides := r.guides(p.account, session, nonZeroTime(p.endAt, now))
	inForce := func(at time.Time) int { return guideAt(guides, nonZeroTime(at, nonZeroTime(p.arrived, now))) }
	pieces := []*part{p}
	if inForce(p.startAt) != inForce(p.endAt) {
		pieces = partitionPart(p, func(iv timeInterval) string {
			if p.signal == Metrics {
				return strconv.Itoa(inForce(unixTime(iv.end)))
			}
			return strconv.Itoa(inForce(unixTime(iv.start)))
		})
	}
	for _, pc := range pieces {
		i := inForce(pc.at)
		if i < 0 || guides[i].ID == "" {
			continue
		}
		stamp(pc, semconv.TermaGuideIDKey, guides[i].ID)
		stampValue(pc, semconv.TermaGuideVersionKey, &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(guides[i].Version)}})
		stamp(pc, semconv.TermaGuideSourceKey, guides[i].Source)
	}
	if len(pieces) > 1 {
		p.msg = joinPieces(p.signal, pieces)
	}
}

func guideAt(guides []Guide, at time.Time) int {
	for i := len(guides) - 1; i >= 0; i-- {
		if !guides[i].Since.After(at) {
			return i
		}
	}
	return -1
}

var guideKeys = []string{semconv.TermaGuideIDKey, semconv.TermaGuideVersionKey, semconv.TermaGuideSourceKey}

func (r *Relay) lose(p *part) {
	r.stats.dropped(p.signal, p.lost, p.records)
	r.recordLosses(map[string]int{p.lost: p.records}, r.opts.Now())
}

func (r *Relay) ranIn(c claim.Claim, p *part, how attribution) claim.Claim {
	if c.Root != "" || c.Cwd != "" || how.how != semconv.TermaRelayAttributionCatchAll {
		return c
	}
	session := r.sessionForIn(p.idx, p.session)
	if session == "" || strings.HasPrefix(session, procPrefix) {
		return claim.Claim{}
	}
	own, ok := r.lookup(session)
	if !ok {
		return claim.Claim{}
	}
	if own, ok = own.At(p.pid, p.at); !ok || own.ProjectID != c.ProjectID {
		return claim.Claim{}
	}
	return own
}

func (r *Relay) catchAll() (claim.Claim, bool) {
	if r.opts.CatchAll == nil || r.projects() {
		return claim.Claim{}, false
	}
	return r.opts.CatchAll()
}

func stamp(p *part, key, value string) { stampValue(p, key, strValue(value)) }

func stampValue(p *part, key string, value *commonpb.AnyValue) {
	set := func(res *resourcepb.Resource) {
		for _, kv := range res.Attributes {
			if kv.GetKey() == key {
				kv.Value = proto.CloneOf(value)
				return
			}
		}
		res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: key, Value: proto.CloneOf(value)})
	}
	switch m := p.msg.(type) {
	case *logspb.LogsData:
		for _, rl := range m.GetResourceLogs() {
			set(rl.Resource)
		}
	case *tracepb.TracesData:
		for _, rs := range m.GetResourceSpans() {
			set(rs.Resource)
		}
	case *metricspb.MetricsData:
		for _, rm := range m.GetResourceMetrics() {
			set(rm.Resource)
		}
	}
}

func (ru *rules) homeRelative(p *part) bool {
	if len(ru.homeRelativeScopes) == 0 {
		return false
	}
	declared := func(scope *commonpb.InstrumentationScope) bool {
		return slices.Contains(ru.homeRelativeScopes, scope.GetName())
	}
	switch m := p.msg.(type) {
	case *logspb.LogsData:
		for _, rl := range m.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				if declared(sl.GetScope()) {
					return true
				}
			}
		}
	case *tracepb.TracesData:
		for _, rs := range m.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				if declared(ss.GetScope()) {
					return true
				}
			}
		}
	case *metricspb.MetricsData:
		for _, rm := range m.GetResourceMetrics() {
			for _, sm := range rm.GetScopeMetrics() {
				if declared(sm.GetScope()) {
					return true
				}
			}
		}
	}
	return false
}

func unstamp(p *part, key string) {
	drop := func(res *resourcepb.Resource) {
		if res != nil {
			res.Attributes = slices.DeleteFunc(res.Attributes, func(kv *commonpb.KeyValue) bool { return kv.GetKey() == key })
		}
	}
	switch m := p.msg.(type) {
	case *logspb.LogsData:
		for _, rl := range m.GetResourceLogs() {
			drop(rl.Resource)
		}
	case *tracepb.TracesData:
		for _, rs := range m.GetResourceSpans() {
			drop(rs.Resource)
		}
	case *metricspb.MetricsData:
		for _, rm := range m.GetResourceMetrics() {
			drop(rm.Resource)
		}
	}
}

func strValue(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}
