package history

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"sync"
	"time"
)

type RoutePacer struct {
	t           *Transport
	mu          sync.Mutex
	nextAllowed instant
	gate        pauseGate
}

func (t *Transport) NewRoutePacer() *RoutePacer {
	return &RoutePacer{t: t}
}

func (p *RoutePacer) reserve(decodedBytes, wireBytes int) (time.Duration, slot) {
	now := p.t.instant()
	pace := p.t.paceDuration(decodedBytes)
	wireWait := p.t.wire.debt(now, p.t.WireBytesPerSec)
	p.mu.Lock()
	defer p.mu.Unlock()
	start := laterOf(now, p.nextAllowed)
	until, epoch := p.gate.snapshotAt()
	gated := remainingUntil(until, now) > 0
	start = laterOf(start, until)
	if wireWait > 0 {
		start = laterOf(start, now.add(wireWait))
	}
	p.nextAllowed = start.add(pace)
	return remainingUntil(start, now), slot{pace: pace, end: p.nextAllowed, gated: gated, epoch: epoch, wire: wireBytes}
}

type slot struct {
	pace  time.Duration
	end   instant
	gated bool
	epoch uint64
	wire  int
}

func (p *RoutePacer) overran(s slot, now instant) bool {
	if s.pace <= 0 || remainingUntil(s.end, now) > 0 {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.nextAllowed != s.end
}

func (p *RoutePacer) release(s slot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nextAllowed == s.end {
		p.nextAllowed = p.nextAllowed.add(-s.pace)
	}
}

type pauseGate struct {
	mu    sync.Mutex
	until instant
	epoch uint64
}

func (g *pauseGate) snapshot() (time.Time, uint64) {
	until, epoch := g.snapshotAt()
	return until.wall, epoch
}

func (g *pauseGate) snapshotAt() (instant, uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.until, g.epoch
}

func (g *pauseGate) hold(until time.Time) { g.holdAt(instantOf(until)) }

func (g *pauseGate) holdAt(until instant) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.epoch++
	g.until = laterOf(g.until, until)
}

func (g *pauseGate) bump() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.epoch++
}

func (g *pauseGate) passed(until time.Time) { g.passedAt(instantOf(until)) }

func (g *pauseGate) passedAt(until instant) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.until == until {
		g.until = instant{}
	}
}

func (g *pauseGate) remaining(now instant) time.Duration {
	until, _ := g.snapshotAt()
	return remainingUntil(until, now)
}

func (g *pauseGate) waitNow(ctx context.Context, nowFn func() time.Time, sleep func(context.Context, time.Duration) error) error {
	if nowFn == nil {
		nowFn = time.Now
	}
	var waited instant
	for {
		until, _ := g.snapshotAt()
		d := remainingUntil(until, instantOf(nowFn()))
		if d <= 0 || !waited.isZero() && remainingUntil(until, waited) <= 0 {
			return nil
		}
		if err := sleep(ctx, d); err != nil {
			return err
		}
		waited = until
	}
}

var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return w
}}

func gzipBody(body []byte) ([]byte, bool) {
	if len(body) < gzipMinBytes {
		return body, false
	}
	var buf bytes.Buffer
	buf.Grow(len(body) / 4)
	w := gzipWriters.Get().(*gzip.Writer)
	defer func() {
		w.Reset(io.Discard)
		gzipWriters.Put(w)
	}()
	w.Reset(&buf)
	if _, err := w.Write(body); err != nil {
		return body, false
	}
	if err := w.Close(); err != nil || buf.Len() >= len(body) {
		return body, false
	}
	return buf.Bytes(), true
}
