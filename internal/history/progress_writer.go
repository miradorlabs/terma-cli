package history

import (
	"context"

	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

const (
	progressWriteInterval = 2 * time.Second
	progressTickInterval  = 5 * time.Second
)

type progressWriter struct {
	mu              sync.Mutex
	firstGeneration uint64
	store           *Store
	base            backfillmeta.Status
	last            time.Time
	interval        time.Duration
	now             func() time.Time
	wire            func() int64
	cur             backfillmeta.Status
	lastWire        int64
	lastWireAt      time.Time
	pause           string
}

func newProgressWriter(store *Store, gen uint64, pid int, now func() time.Time, wire func() int64) *progressWriter {
	started := now()
	base := backfillmeta.Status{Generation: gen, State: backfillmeta.StateRunning, StartedAt: started, WorkerPID: pid}
	if prev, ok, err := store.ReadBackfillStatus(context.Background()); err == nil && ok && backfillmeta.CarriesCounters(prev, gen) {
		base.SessionsDone, base.SessionsFailed, base.BytesSent, base.WireBytesSent = prev.SessionsDone, prev.SessionsFailed, prev.BytesSent, prev.WireBytesSent
		base.SessionsRemaining = prev.SessionsRemaining
		if !prev.StartedAt.IsZero() {
			base.StartedAt = prev.StartedAt
		}
	}
	if wire == nil {
		wire = func() int64 { return 0 }
	}
	p := &progressWriter{store: store, base: base, interval: progressWriteInterval, now: now, wire: wire}
	p.cur = base
	p.lastWire, p.lastWireAt = wire(), started
	return p
}

func newFailures(sum *Summary) int {
	n := 0
	for _, f := range sum.Failed {
		if !f.Previously {
			n++
		}
	}
	return n
}

func handledSessions(sum *Summary) int {
	n := sum.SentSessions + newFailures(sum)
	for _, v := range sum.SkippedSessions {
		n += v
	}
	return n
}

func (p *progressWriter) observe(sum *Summary, remaining int, force bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cur.SessionsDone = p.base.SessionsDone + sum.SentSessions
	p.cur.SessionsFailed = p.base.SessionsFailed + newFailures(sum)
	p.cur.BytesSent = p.base.BytesSent + sum.SentBytes
	if remaining >= 0 {
		p.cur.SessionsRemaining = remaining
	}
	if sum.SkippedSegments[SkipRecordTooLarge] > 0 || sum.SkippedSessions[SkipRecordTooLarge] > 0 {
		p.cur.LastError = backfillmeta.DroppedWarning
	}
	p.flushLocked(force)
}

func (p *progressWriter) tick() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flushLocked(true)
}

func (p *progressWriter) setPause(state string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if state == p.pause {
		return
	}
	p.pause = state
	p.flushLocked(true)
}

func (p *progressWriter) startTicker() func() {
	if p == nil {
		return func() {}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(progressTickInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				p.tick()
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(stop) })
		<-done
	}
}

func (p *progressWriter) flushLocked(force bool) {
	now := p.now()
	if !force && !p.last.IsZero() && now.Sub(p.last) < p.interval {
		return
	}
	p.last = now
	sent := p.wire()
	if elapsed := now.Sub(p.lastWireAt); elapsed >= time.Second {
		p.cur.CurrentRateBps = (sent - p.lastWire) * int64(time.Second) / int64(elapsed)
		p.lastWire, p.lastWireAt = sent, now
	}
	st := p.cur
	st.WireBytesSent = p.base.WireBytesSent + sent
	st.State = backfillmeta.StateRunning
	switch p.pause {
	case PauseStateOffline:
		st.State = backfillmeta.StateOffline
	case PauseStateThrottled:
		st.State = backfillmeta.StateThrottled
	}
	if prev, ok, err := p.store.ReadBackfillStatus(context.Background()); err == nil && ok {
		if prev.Generation == st.Generation {
			st.DeferredFingerprint, st.DeferredPasses = prev.DeferredFingerprint, prev.DeferredPasses
			if st.LastError == "" {
				st.LastError = prev.LastError
			}
		} else if prev.HasDropsSince(p.firstGeneration) {
			st.LastError = backfillmeta.DroppedWarning
		}
	}
	st.UpdatedAt = now
	_ = p.store.WriteBackfillStatus(context.Background(), st)
}
