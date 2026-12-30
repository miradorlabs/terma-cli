package relay

import (
	"cmp"
	"context"
	"maps"
	"time"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (r *Relay) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	if r.projects() && r.outbox.dir != "" {
		r.lossFileMu.Lock()
		_, _ = PurgeOldOutbox(r.outbox.dir, time.Now())
		r.lossFileMu.Unlock()
	}
	r.janitor(time.Now())
	r.recoverOutbox()
	lastJanitor := time.Now()
	lastBeat := r.opts.Now().Add(min(time.Minute, r.opts.HeartbeatEvery) - r.opts.HeartbeatEvery)
	beaten := false
	for {
		select {
		case <-ctx.Done():
			r.sweep()
			r.dropHeldAtExit()
			close(r.stopping)
			done := make(chan struct{})
			go func() { r.wg.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(r.opts.Grace):
				r.cancelSend()
				<-done
			}
			r.cancelSend()
			r.flushLosses()
			r.countQueuedAtExit()
			return
		case <-tick.C:
			r.sweep()
			if now := time.Now(); now.Sub(lastJanitor) >= time.Minute {
				r.janitor(now)
				lastJanitor = now
			}
			if now := r.opts.Now(); now.Sub(lastBeat) >= r.opts.HeartbeatEvery {
				reason := semconv.TermaRelayHeartbeatReasonInterval
				if !beaten {
					reason, beaten = semconv.TermaRelayHeartbeatReasonStart, true
				}
				r.wg.Go(func() { _ = r.heartbeat(ctx, reason, "") })
				lastBeat = now
			}
		}
	}
}

func (r *Relay) janitor(now time.Time) {
	for rt, gone := range r.sweepOutbox(now) {
		r.mu.Lock()
		s := r.senders[rt]
		r.mu.Unlock()
		if s != nil {
			s.forget(gone)
		}
	}
	r.mu.Lock()
	retry := r.projectDiscoverErr
	r.mu.Unlock()
	if retry {
		r.recoverProjectOutbox()
	}
}

func (r *Relay) dropHeldAtExit() {
	r.deliverMu.Lock()
	defer r.deliverMu.Unlock()
	r.mu.Lock()
	held := maps.Clone(r.held)
	clear(r.held)
	pinned := maps.Clone(r.pinnedHold)
	clear(r.pinnedHold)
	r.heldN, r.heldBytes = 0, 0
	lost := r.policyLost
	r.policyLost = 0
	r.mu.Unlock()
	defer func() { r.recordLosses(map[string]int{lostPolicyTimeout: lost}, r.opts.Now()) }()
	for key, parts := range held {
		for _, h := range parts {
			v := r.judge(key, h.p)
			why := v.why
			if v.ok {
				why = "claimed"
			}
			if v.ok || why == whyNoKey {
				lost += h.p.records
			}
			r.dropStats(h.p.signal, why+"_at_exit", v.blocker, h.p.records)
			if r.opts.Logf != nil {
				c, _ := r.lookup(r.sessionForIn(h.p.idx, key))
				r.opts.Logf("drop %s_at_exit %s: %d %s from pid %d; claim %q pids %v", why, key, h.p.records, h.p.signal, h.p.pid, c.ProjectID, c.PIDs)
			}
		}
	}
	for _, parts := range pinned {
		for _, h := range parts {
			why := cmp.Or(h.pin.why, "claimed")
			if !h.awaitingPolicy.IsZero() || why == whyNoKey || why == "claimed" {
				lost += h.p.records
			}
			r.dropStats(h.p.signal, why+"_at_exit", h.pin.blocker, h.p.records)
		}
	}
}

func (r *Relay) countQueuedAtExit() {
	routes, _ := r.outbox.routes()
	for _, rt := range routes {
		entries, _ := r.outbox.list(rt)
		for _, e := range entries {
			r.stats.add("queued_at_exit."+string(e.signal), e.records)
		}
	}
	projects, _ := r.outbox.projectRoutes()
	for _, rt := range projects {
		entries, _ := r.outbox.listProject(rt)
		for _, e := range entries {
			r.stats.add("queued_at_exit."+string(e.signal), e.records)
		}
	}
}

func (r *Relay) Holding() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.heldN > 0
}

func (r *Relay) Quiesce(quiet time.Duration) bool { return r.quiesce(quiet, false) }

func (r *Relay) QuiesceDroppingPolicyWaits(quiet time.Duration) bool { return r.quiesce(quiet, true) }

func (r *Relay) quiesce(quiet time.Duration, dropPolicyWaits bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	waiting := r.heldN
	if dropPolicyWaits {
		for _, parts := range r.held {
			for _, h := range parts {
				if !h.awaitingPolicy.IsZero() {
					waiting -= h.p.records
				}
			}
		}
		for _, parts := range r.pinnedHold {
			for _, h := range parts {
				if !h.awaitingPolicy.IsZero() {
					waiting -= h.p.records
				}
			}
		}
	}
	if waiting > 0 || r.inflight > 0 || r.opts.Now().Sub(r.lastSeen) < quiet {
		return false
	}
	r.refusing = true
	return true
}

func (r *Relay) Idle() (time.Duration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.heldN > 0 {
		return 0, false
	}
	for _, s := range r.senders {
		if s.busy() {
			return 0, false
		}
	}
	for _, s := range r.projectSenders {
		if s.busy() {
			return 0, false
		}
	}
	return r.opts.Now().Sub(r.lastSeen), true
}
