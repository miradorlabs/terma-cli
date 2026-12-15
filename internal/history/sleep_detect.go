package history

import (
	"context"
	"sync"
	"time"
)

const (
	sleepJumpThreshold = 30 * time.Second
	sleepSliceMax      = 15 * time.Second
	wakeCooldown       = 5 * time.Second
)

var monoEpoch = time.Now()

type instant struct {
	wall time.Time
	mono time.Duration
}

func instantOf(t time.Time) instant {
	return instant{wall: t.Round(0), mono: t.Sub(monoEpoch)}
}

func (i instant) isZero() bool { return i.wall.IsZero() }

func (i instant) add(d time.Duration) instant {
	return instant{wall: i.wall.Add(d), mono: i.mono + d}
}

func remainingUntil(deadline, now instant) time.Duration {
	if deadline.isZero() {
		return 0
	}
	return min(deadline.wall.Sub(now.wall), deadline.mono-now.mono)
}

func laterOf(a, b instant) instant {
	if a.isZero() {
		return b
	}
	if b.isZero() {
		return a
	}
	if remainingUntil(b, a) > 0 {
		return b
	}
	return a
}

type wakeClock struct {
	read  func() instant
	after func(time.Duration) (<-chan time.Time, func())
}

func realWakeClock(nowFn func() time.Time) wakeClock {
	if nowFn == nil {
		nowFn = time.Now
	}
	return wakeClock{read: func() instant { return instantOf(nowFn()) }, after: realAfter}
}

func sleepWallAware(ctx context.Context, d time.Duration, nowFn func() time.Time, onWake func()) error {
	return sleepWallMono(ctx, d, realWakeClock(nowFn), onWake)
}

func sleepWallMono(ctx context.Context, d time.Duration, clk wakeClock, onWake func()) error {
	if d <= 0 {
		return ctx.Err()
	}
	start := clk.read()
	deadline := start.add(d)
	last := start
	for {
		left := remainingUntil(deadline, last)
		if left <= 0 {
			return nil
		}
		fired, stop := clk.after(min(left, sleepSliceMax))
		select {
		case <-ctx.Done():
			stop()
			return ctx.Err()
		case <-fired:
		}
		cur := clk.read()
		if cur.wall.Sub(last.wall)-(cur.mono-last.mono) > sleepJumpThreshold && onWake != nil {
			onWake()
		}
		last = cur
	}
}

type wakeNotifier struct {
	mu    sync.Mutex
	fired bool
	last  instant
	fn    func()
}

func (w *wakeNotifier) fire(now instant) {
	if w == nil || w.fn == nil {
		return
	}
	w.mu.Lock()
	if w.fired && now.mono-w.last.mono < wakeCooldown {
		w.mu.Unlock()
		return
	}
	w.fired, w.last = true, now
	w.mu.Unlock()
	w.fn()
}
