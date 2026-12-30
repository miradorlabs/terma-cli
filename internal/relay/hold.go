package relay

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const traceTTL = time.Hour

const (
	maxHeld      = 50000
	maxHeldBytes = 64 << 20
)

const maxTraces = 100000

const policyHold = 15 * time.Minute

type heldPart struct {
	p              *part
	at             time.Time
	size           int
	awaitingPolicy time.Time
	pin            *pinnedDest
}

type pinnedDest struct {
	q            Queued
	c            claim.Claim
	how          attribution
	why, blocker string
}

type traceSession struct {
	session string
	claimed bool
	at      time.Time
}

func (r *Relay) hasHeld(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.held[key]) > 0 || len(r.pinnedHold[key]) > 0
}
func (r *Relay) hold(p *part, awaitingPolicy bool) { r.holdInto(p, awaitingPolicy, nil) }

func (r *Relay) holdInto(p *part, awaitingPolicy bool, pin *pinnedDest) {
	size := proto.Size(p.msg)
	r.mu.Lock()
	defer r.mu.Unlock()
	refuse := func() {
		r.stats.dropped(p.signal, "unclaimed_overflow", p.records)
		if awaitingPolicy {
			r.policyLost += p.records
		}
	}
	if p.records > maxHeld || size > maxHeldBytes {
		refuse()
		return
	}
	for r.heldN+p.records > maxHeld || r.heldBytes+size > maxHeldBytes {
		if !r.evictOldestLocked() {
			refuse()
			return
		}
	}
	h := heldPart{p: p, at: r.opts.Now(), size: size, pin: pin}
	if awaitingPolicy {
		h.awaitingPolicy = h.at
	}
	dst := r.held
	if pin != nil {
		dst = r.pinnedHold
	}
	dst[p.session] = append(dst[p.session], h)
	r.heldN += p.records
	r.heldBytes += size
	r.stats.add("held_parts", 1)
}

func (r *Relay) evictOldestLocked() bool {
	var victim string
	var at time.Time
	dst := r.held
	for i, m := range []map[string][]heldPart{r.held, r.held, r.pinnedHold} {
		for key, parts := range m {
			unnamed := strings.HasPrefix(key, tracePrefix) || strings.HasPrefix(key, procPrefix)
			if len(parts) == 0 || (i == 0 && !unnamed) {
				continue
			}
			if victim == "" || parts[0].at.Before(at) {
				victim, at, dst = key, parts[0].at, m
			}
		}
		if victim != "" {
			break
		}
	}
	if victim == "" {
		return false
	}
	h := dst[victim][0]
	dst[victim] = dst[victim][1:]
	if len(dst[victim]) == 0 {
		delete(dst, victim)
	}
	r.heldN -= h.p.records
	r.heldBytes -= h.size
	if !h.awaitingPolicy.IsZero() {
		r.policyLost += h.p.records
	}
	r.stats.dropped(h.p.signal, "unclaimed_evicted", h.p.records)
	return true
}

func (r *Relay) sweep() {
	if r.fenced() {
		r.observeLane()
	}
	now := r.opts.Now()
	r.mu.Lock()
	keys := make([]string, 0, len(r.held))
	for k := range r.held {
		keys = append(keys, k)
	}
	pinnedKeys := slices.Collect(maps.Keys(r.pinnedHold))
	for id, t := range r.index.traces {
		if now.Sub(t.at) >= traceTTL {
			delete(r.index.traces, id)
		}
	}
	r.mu.Unlock()
	r.watchProcesses(now)
	r.cache.expire(now)
	r.dropDeselected()

	r.deliverMu.Lock()
	defer r.deliverMu.Unlock()
	r.mu.Lock()
	lost := r.policyLost
	r.policyLost = 0
	r.mu.Unlock()
	defer func() { r.recordLosses(map[string]int{lostPolicyTimeout: lost}, now) }()
	for _, key := range keys {
		hold := r.opts.Hold
		if strings.HasPrefix(key, tracePrefix) || strings.HasPrefix(key, procPrefix) {
			hold = r.opts.TraceHold
		}
		r.mu.Lock()
		parts := r.held[key]
		r.mu.Unlock()
		var keep, pin []heldPart
		var out []verdictPart
		current := make([]heldPart, 0, len(parts))
		for _, h := range parts {
			if h.p.lost == "" && r.staleLane(h.p.account, h.p.gen) {
				r.stats.dropped(h.p.signal, "before_lane", h.p.records)
				continue
			}
			current = append(current, h)
		}
		for _, h := range r.expandHeldPieces(key, current) {
			v := r.judge(key, h.p)
			why, ok := v.why, v.ok
			switch {
			case why != whyNoKey:
				h.awaitingPolicy = time.Time{}
			case h.awaitingPolicy.IsZero():
				h.awaitingPolicy = now
			}
			limit := hold
			if h.p.start && why == whyUnclaimed {
				limit = max(hold, r.opts.TraceHold)
			}
			if !ok && !h.p.narrow && !h.p.claimed && why != whyNoKey && now.Sub(h.at) >= limit {
				if cc, cok := r.catchAll(); cok {
					if cpol, pok := r.resolve(cc, h.p.account); pok && !cpol.RequireClaim {
						v, ok = verdict{c: cc, pol: cpol, ok: true, how: attribution{how: semconv.TermaRelayAttributionCatchAll}}, true
						r.stats.add("caught_by_default."+string(h.p.signal), h.p.records)
					}
				}
			}
			if ok || v.pin != nil {
				switch r.bindable(h.p) {
				case laneStale:
					r.stats.dropped(h.p.signal, "before_lane", h.p.records)
					continue
				case laneUncertain:
					if now.Sub(h.at) < limit {
						keep = append(keep, h)
					} else {
						r.lose(&part{signal: h.p.signal, records: h.p.records, lost: lostUnreadable})
					}
					continue
				}
			}
			switch {
			case ok:
				out = append(out, verdictPart{v, h.p})
			case v.pin != nil:
				hp := heldPart{
					p:   h.p,
					pin: &pinnedDest{q: *v.pin, c: v.c, how: v.how, why: why, blocker: v.blocker},
				}
				if why == whyNoKey || why == string(WhyBlocked) || why == string(WhyNoState) {
					hp.awaitingPolicy = now
				}
				pin = append(pin, hp)
			case !r.projects() && why == whyNoKey && now.Sub(h.awaitingPolicy) < policyHold:
				keep = append(keep, h)
			case why == whyNoKey || why == whyWidened || why == whyNotCollected || v.final || now.Sub(h.at) >= limit:
				if why == whyNoKey {
					why = lostPolicyTimeout
					lost += h.p.records
				}
				r.dropStats(h.p.signal, why, v.blocker, h.p.records)
				if r.opts.Logf != nil {
					c, _ := r.lookup(r.sessionForIn(h.p.idx, key))
					r.opts.Logf("drop %s %s: %d %s from pid %d; claim %q pids %v", why, key, h.p.records, h.p.signal, h.p.pid, c.ProjectID, c.PIDs)
				}
			default:
				keep = append(keep, h)
			}
		}
		r.mu.Lock()
		for _, h := range parts {
			r.heldN -= h.p.records
			r.heldBytes -= h.size
		}
		for _, h := range keep {
			r.heldN += h.p.records
			r.heldBytes += h.size
		}
		if len(keep) == 0 {
			delete(r.held, key)
		} else {
			r.held[key] = keep
		}
		r.mu.Unlock()
		for _, pn := range pin {
			r.holdInto(pn.p, !pn.awaitingPolicy.IsZero(), pn.pin)
		}
		for _, rel := range out {
			r.stats.add("released_after_hold", rel.p.records)
			r.deliver(rel.v, rel.p)
		}
	}
	r.sweepPinned(pinnedKeys, now, &lost)
}
func (r *Relay) expandHeldPieces(key string, parts []heldPart) (out []heldPart) {
	for _, h := range parts {
		for _, pc := range r.pieces(key, h.p) {
			if pc != h.p {
				h.p, h.size = pc, proto.Size(pc.msg)
			}
			out = append(out, h)
		}
	}
	return out
}

type readyPolicy struct {
	pol Policy
	ok  bool
}

func (r *Relay) sweepPinned(keys []string, now time.Time, lost *int) {
	rcs := map[[2]string]Rechecker{}
	ready := map[[3]string]readyPolicy{}
	for _, key := range keys {
		hold := r.opts.Hold
		if strings.HasPrefix(key, tracePrefix) || strings.HasPrefix(key, procPrefix) {
			hold = r.opts.TraceHold
		}
		r.mu.Lock()
		parts := r.pinnedHold[key]
		r.mu.Unlock()
		var keep []heldPart
		var out []verdictPart
		var dn, db int
		retain := func(h heldPart) {
			keep = append(keep, h)
			dn += h.p.records
			db += h.size
		}
		for _, h := range parts {
			dn -= h.p.records
			db -= h.size
			if h.p.lost == "" && r.staleLane(h.p.account, h.p.gen) {
				r.stats.dropped(h.p.signal, "before_lane", h.p.records)
				continue
			}
			pn := h.pin
			if !r.projects() || !r.laneActive(h.p.account) {
				if r.projects() && now.Sub(h.at) < hold {
					retain(h)
				} else {
					if !h.awaitingPolicy.IsZero() {
						*lost += h.p.records
					}
					r.dropStats(h.p.signal, cmp.Or(pn.why, string(WhyBlocked)), pn.blocker, h.p.records)
				}
				continue
			}
			rk := [2]string{pn.q.Enrollment, h.p.account}
			if rcs[rk] == nil {
				rcs[rk] = r.opts.Router.Recheck(rk[0], rk[1])
			}
			res, waits := rcs[rk].ProjectWaits()
			if !waits {
				res = rcs[rk].Entry(pn.q)
			}
			switch {
			case res.Verdict == Discard:
				r.dropStats(h.p.signal, res.Why.reason(), res.Blocker, h.p.records)
				continue
			case res.Verdict == SendNow || res.Why == WhyBlocked && h.p.account != sendas.NoPersonLane:
				tk := [3]string{pn.q.Enrollment, pn.c.Tool, h.p.account}
				tr, cached := ready[tk]
				if !cached {
					tr.pol, tr.ok = r.projectReady(tk[0], tk[1], tk[2], res.Verdict == SendNow)
					ready[tk] = tr
				}
				saved := tr.ok
				if tr.ok {
					switch r.bindable(h.p) {
					case laneStale:
						r.stats.dropped(h.p.signal, "before_lane", h.p.records)
					case laneUncertain:
						retain(h)
					default:
						v := verdict{ok: true, pol: tr.pol, c: pn.c, q: &pn.q, how: pn.how}
						if res.Verdict == SendNow {
							out = append(out, verdictPart{v, h.p})
						} else {
							saved = r.saveEarly(v, h.p)
						}
					}
				}
				if saved {
					continue
				}
				if res.Verdict == SendNow {
					pn.why = whyNoKey
					res.Why = WhyNoState
				} else {
					pn.why, pn.blocker = res.Why.reason(), res.Blocker
				}
			default:
				pn.why = res.Why.reason()
				pn.blocker = res.Blocker
			}
			if res.Why == WhyBlocked || res.Why == WhyNoState {
				h.awaitingPolicy = nonZeroTime(h.awaitingPolicy, now)
				if now.Sub(h.awaitingPolicy) < policyHold {
					retain(h)
					continue
				}
				*lost += h.p.records
				if res.Why == WhyNoState {
					pn.why = lostPolicyTimeout
				}
			} else if now.Sub(h.at) < hold {
				h.awaitingPolicy = time.Time{}
				retain(h)
				continue
			}
			r.dropStats(h.p.signal, pn.why, pn.blocker, h.p.records)
		}
		r.mu.Lock()
		r.heldN += dn
		r.heldBytes += db
		if len(keep) == 0 {
			delete(r.pinnedHold, key)
		} else {
			r.pinnedHold[key] = keep
		}
		r.mu.Unlock()
		for _, rel := range out {
			r.stats.add("released_after_hold", rel.p.records)
			r.deliver(rel.v, rel.p)
		}
	}
}

func (r *Relay) saveEarly(v verdict, p *part) bool {
	return !r.dress(v.pol, p, v.q.Project, v.c, v.how) || r.saveProject(*v.q, v.c.Tool, p) == nil
}

type verdictPart struct {
	v verdict
	p *part
}

type laneIndex struct {
	traces map[string]traceSession
	procs  map[int]*procState
}

func newLaneIndex() *laneIndex {
	return &laneIndex{traces: map[string]traceSession{}, procs: map[int]*procState{}}
}

func (r *Relay) learnTrace(traceID, session string, claimed bool) {
	r.learnTraceIn(r.currentIndex(), traceID, session, claimed)
}

func (r *Relay) currentIndex() *laneIndex {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.index
}

func (r *Relay) learnTraceIn(idx *laneIndex, traceID, session string, claimed bool) {
	if idx == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, known := idx.traces[traceID]; !known && len(idx.traces) >= maxTraces {
		r.stats.add("trace_index_full", 1)
		return
	}
	idx.traces[traceID] = traceSession{session, claimed, r.opts.Now()}
}

func (r *Relay) traceOfIn(idx *laneIndex, traceID string) (session string, claimed bool) {
	if idx == nil {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t := idx.traces[traceID]
	return t.session, t.claimed
}

func (r *Relay) sessionForIn(idx *laneIndex, key string) string {
	if id, ok := strings.CutPrefix(key, tracePrefix); ok {
		session, _ := r.traceOfIn(idx, id)
		return session
	}
	return key
}
