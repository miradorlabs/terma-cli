package history

import (
	"context"
	"time"
)

const RetryPhaseDiscover = "discover"

const heartbeatGraceMax = time.Second

func (k *Keepalive) Heartbeat(ctx context.Context, phase string) (stop func()) {
	if k == nil {
		return func() {}
	}
	halt, done := make(chan struct{}), make(chan struct{})
	start := k.now()
	grace := min(heartbeatGraceMax, k.interval/4)
	go func() {
		defer close(done)
		for {
			fired, cancel := k.after(max(k.untilDue(), 0) + grace)
			select {
			case <-halt:
				cancel()
				return
			case <-ctx.Done():
				cancel()
				return
			case <-fired:
			}
			select {
			case <-halt:
				return
			default:
			}
			if k.untilDue() <= 0 {
				k.fire(RetryWaitEvent{Phase: phase, Elapsed: k.now().Sub(start)})
			}
		}
	}()
	var stopped bool
	return func() {
		if stopped {
			return
		}
		stopped = true
		close(halt)
		<-done
	}
}
