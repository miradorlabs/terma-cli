package daemon

import (
	"context"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/relay"
)

const backfillStatusRead = 2 * time.Second

func (b *Backfill) Stats() *relay.HistoryBackfillStats {
	b.statsMu.Lock()
	defer b.statsMu.Unlock()
	now := b.cfg.Now()
	if !b.statsAt.IsZero() && now.Sub(b.statsAt) < b.cfg.StatsMaxAge {
		return cloneStats(b.statsSnap)
	}
	b.statsSnap, b.statsAt = b.readStats(), now
	return cloneStats(b.statsSnap)
}

func cloneStats(s *relay.HistoryBackfillStats) *relay.HistoryBackfillStats {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

func (b *Backfill) pickJob() (backfillmeta.Job, bool, int) {
	b.mu.Lock()
	running, pid := b.running, b.pid
	b.mu.Unlock()
	if running != nil {
		if current, found, err := backfillmeta.LoadJob(b.cfg.StateDir, running.Account, running.Profile); err == nil && found {
			if current.Generation != running.Generation {
				pid = 0
			}
			return current, true, pid
		}
	}
	jobs, _ := backfillmeta.DiscoverJobs(b.cfg.StateDir)
	if len(jobs) == 0 {
		return backfillmeta.Job{}, false, 0
	}
	for _, j := range jobs {
		if j.DesiredState == backfillmeta.DesiredRunning {
			return j, true, 0
		}
	}
	return jobs[len(jobs)-1], true, 0
}

func (b *Backfill) readStats() *relay.HistoryBackfillStats {
	j, ok, pid := b.pickJob()
	if !ok {
		return nil
	}
	var prev backfillmeta.Status
	if path, err := backfillmeta.DBPath(b.cfg.StateDir, j.Account, j.Profile); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), backfillStatusRead)
		prev, _, _ = backfillmeta.ReadStatus(ctx, path)
		cancel()
	}
	now := b.cfg.Now()
	st := j.DisplayStatus(prev, pid, now)
	out := &relay.HistoryBackfillStats{
		Profile: j.Profile, DesiredState: j.DesiredState, Generation: j.Generation, Running: pid != 0, WorkerPID: pid, State: st.State,
		SessionsDone: st.SessionsDone, SessionsRemaining: st.SessionsRemaining, SessionsFailed: st.SessionsFailed,
		BytesSent: st.BytesSent, WireBytesSent: st.WireBytesSent, CurrentRateBps: st.CurrentRateBps,
		LastError: st.LastError, StartedAt: st.StartedAt, UpdatedAt: st.UpdatedAt,
	}
	if j.DesiredState != backfillmeta.DesiredRunning {
		return out
	}
	if j.NextAttemptAt.After(now) {
		out.NextAttemptAt = j.NextAttemptAt
	}
	if pid != 0 {
		return out
	}
	if h := b.holdFor(j); h.until.After(now) && !h.until.Before(out.NextAttemptAt) {
		out.State, out.NextAttemptAt = h.state, h.until
		if h.lastErr != "" {
			out.LastError = h.lastErr
		}
	}
	return out
}
