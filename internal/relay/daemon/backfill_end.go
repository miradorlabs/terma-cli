package daemon

import (
	"context"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func (b *Backfill) idleEnd(ctx context.Context) func() {
	if b.cfg.RetryEnd == nil {
		return func() {}
	}
	jobs, _ := backfillmeta.DiscoverJobs(b.cfg.StateDir)
	for range jobs {
		j := jobs[b.endCursor%len(jobs)]
		b.endCursor = (b.endCursor + 1) % len(jobs)
		if j.ServerKey || j.DesiredState != backfillmeta.DesiredRunning && j.DesiredState != backfillmeta.DesiredIdle {
			continue
		}
		work, cancel := context.WithTimeout(ctx, 5*time.Second)
		done := make(chan struct{})
		go func() { defer close(done); b.cfg.RetryEnd(work, j) }()
		return func() { cancel(); <-done }
	}
	return func() {}
}
