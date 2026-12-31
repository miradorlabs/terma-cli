package cli

import (
	"context"
	"time"

	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	hookQueueEvery   = 15 * time.Second
	hookQueueSettled = 30 * time.Second
	hookQueueMinWait = time.Minute
	hookQueueMaxWait = time.Hour
)

type hookQueue struct {
	spool *spool.Spool
	flush func()
	retry time.Time
	next  time.Time
	wait  time.Duration
}

func (q *hookQueue) check(now time.Time) {
	changed, queued := q.spool.Queued()
	if !queued {
		q.next, q.wait = time.Time{}, 0
		return
	}
	retry := q.spool.NextRetry()
	if !retry.Equal(q.retry) {
		q.retry, q.next, q.wait = retry, time.Time{}, 0
	}
	if now.Before(retry) || now.Before(q.next) || now.Sub(changed) < hookQueueSettled {
		return
	}
	q.wait = min(max(2*q.wait, hookQueueMinWait), hookQueueMaxWait)
	q.next = now.Add(q.wait)
	q.flush()
}

func (app *App) flushHookQueue(ctx context.Context) {
	s := app.openSpool()
	if s == nil {
		return
	}
	q := hookQueue{spool: s, flush: spawnFlush}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(hookQueueEvery):
			q.check(time.Now())
		}
	}
}
