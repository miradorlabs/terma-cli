package history

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	wireBurstBytes     = 32 << 10
	wireQuantumBytes   = 16 << 10
	bodyStreamDeadline = 20 * time.Second
)

type wireLimiter struct {
	mu  sync.Mutex
	tat instant
}

func byteDuration(n, rate int64) time.Duration {
	if n <= 0 || rate <= 0 {
		return 0
	}
	return time.Duration(n * int64(time.Second) / rate)
}

func (w *wireLimiter) debt(now instant, rate int64) time.Duration {
	if rate <= 0 {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return max(0, remainingUntil(w.tat, now)-byteDuration(wireBurstBytes, rate))
}

func (w *wireLimiter) charge(now instant, n, rate int64) time.Duration {
	if rate <= 0 || n <= 0 {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tat = laterOf(w.tat, now).add(byteDuration(n, rate))
	return max(0, remainingUntil(w.tat, now)-byteDuration(wireBurstBytes, rate))
}

func (w *wireLimiter) refund(n, rate int64) {
	if rate <= 0 || n <= 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.tat.isZero() {
		w.tat = w.tat.add(-byteDuration(n, rate))
	}
}

func requestRate(wireRate int64, workers, bodyLen int) (int64, bool) {
	share := wireRate / int64(max(workers, 1))
	floor := (int64(bodyLen)*int64(time.Second) + int64(bodyStreamDeadline) - 1) / int64(bodyStreamDeadline)
	return max(share, floor), floor > share
}

type pacedReader struct {
	ctx      context.Context
	t        *Transport
	src      *bytes.Reader
	rate     int64
	reqRate  int64
	floored  bool
	charged  int64
	sent     atomic.Int64
	start    instant
	finished atomic.Bool
}

func (t *Transport) newPacedReader(ctx context.Context, body []byte, chargeUpfront bool) *pacedReader {
	rate := t.WireBytesPerSec
	r := &pacedReader{ctx: ctx, t: t, src: bytes.NewReader(body), rate: rate}
	r.reqRate, r.floored = requestRate(rate, t.wireWorkers, len(body))
	if r.floored {
		r.start = t.instant()
		if chargeUpfront {
			t.wire.charge(r.start, int64(len(body)), rate)
			r.charged = int64(len(body))
		}
	}
	return r
}

func (r *pacedReader) Read(p []byte) (int, error) {
	if r.src.Len() == 0 {
		return 0, io.EOF
	}
	n := min(len(p), wireQuantumBytes, r.src.Len())
	var wait time.Duration
	if r.floored {
		due := r.start.add(byteDuration(r.sent.Load()+int64(n), r.reqRate))
		wait = remainingUntil(due, r.t.instant())
	} else {
		wait = r.t.wire.charge(r.t.instant(), int64(n), r.rate)
	}
	if wait > 0 {
		if err := r.t.sleep(r.ctx, wait); err != nil {
			if !r.floored {
				r.t.wire.refund(int64(n), r.rate)
			}
			return 0, err
		}
	}
	got, err := r.src.Read(p[:n])
	r.sent.Add(int64(got))
	r.t.wireSent.Add(int64(got))
	return got, err
}

func (r *pacedReader) Close() error {
	if r.finished.CompareAndSwap(false, true) {
		r.t.wire.refund(r.charged-r.sent.Load(), r.rate)
	}
	return nil
}

func (t *Transport) attachBody(ctx context.Context, req *http.Request, body []byte) {
	req.ContentLength = int64(len(body))
	if t.WireBytesPerSec <= 0 || len(body) == 0 {
		req.Body = &countingBody{t: t, r: bytes.NewReader(body)}
		req.GetBody = func() (io.ReadCloser, error) { return &countingBody{t: t, r: bytes.NewReader(body)}, nil }
		if len(body) == 0 {
			req.Body = http.NoBody
			req.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
		}
		return
	}
	req.Body = t.newPacedReader(ctx, body, true)
	req.GetBody = func() (io.ReadCloser, error) { return t.newPacedReader(ctx, body, false), nil }
}

type countingBody struct {
	t *Transport
	r *bytes.Reader
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.t.wireSent.Add(int64(n))
	return n, err
}

func (c *countingBody) Close() error { return nil }

func (t *Transport) WireBytesSent() int64 {
	if t == nil {
		return 0
	}
	return t.wireSent.Load()
}
