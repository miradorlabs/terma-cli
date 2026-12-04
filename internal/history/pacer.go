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
	nextAllowed time.Time
	gate        pauseGate
}

func (t *Transport) NewRoutePacer() *RoutePacer {
	return &RoutePacer{t: t}
}

func (p *RoutePacer) reserve(n int) (time.Duration, slot) {
	now := p.t.now()
	pace := p.t.paceDuration(n)
	p.mu.Lock()
	defer p.mu.Unlock()
	start := now
	if p.nextAllowed.After(start) {
		start = p.nextAllowed
	}
	gated := false
	if until := p.gate.get(); until.After(start) {
		start, gated = until, true
	}
	p.nextAllowed = start.Add(pace)
	return start.Sub(now), slot{pace: pace, end: p.nextAllowed, gated: gated}
}

type slot struct {
	pace  time.Duration
	end   time.Time
	gated bool
}

func (p *RoutePacer) release(s slot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nextAllowed.Equal(s.end) {
		p.nextAllowed = p.nextAllowed.Add(-s.pace)
	}
}

type pauseGate struct {
	mu    sync.Mutex
	until time.Time
}

func (g *pauseGate) get() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.until
}

func (g *pauseGate) hold(until time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if until.After(g.until) {
		g.until = until
	}
}

func (g *pauseGate) passed(until time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.until.Equal(until) {
		g.until = time.Time{}
	}
}

func (g *pauseGate) wait(ctx context.Context, sleep func(context.Context, time.Duration) error) error {
	var waited time.Time
	for {
		until := g.get()
		d := time.Until(until)
		if d <= 0 || !until.After(waited) {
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
