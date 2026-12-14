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
		return *running, true, pid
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
	out := &relay.HistoryBackfillStats{
		Profile:      j.Profile,
		DesiredState: j.DesiredState,
		Generation:   j.Generation,
		Running:      pid != 0,
		WorkerPID:    pid,
		State:        j.DesiredState,
	}
	if path, err := backfillmeta.DBPath(b.cfg.StateDir, j.Account, j.Profile); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), backfillStatusRead)
		st, found, err := backfillmeta.ReadStatus(ctx, path)
		cancel()
		if err == nil && found {
			var current bool
			st, current = j.Status(st)
			if current {
				out.State = st.State
			}
			out.SessionsDone, out.SessionsRemaining, out.SessionsFailed = st.SessionsDone, st.SessionsRemaining, st.SessionsFailed
			out.BytesSent, out.WireBytesSent, out.CurrentRateBps = st.BytesSent, st.WireBytesSent, st.CurrentRateBps
			out.LastError, out.StartedAt, out.UpdatedAt = st.LastError, st.StartedAt, st.UpdatedAt
		}
	}
	switch j.DesiredState {
	case backfillmeta.DesiredPaused:
		out.State = backfillmeta.StatePaused
	case backfillmeta.DesiredRunning:
		if pid != 0 && !backfillmeta.Waiting(out.State) {
			out.State = backfillmeta.StateRunning
		}
	}
	lastError := out.LastError
	b.mu.Lock()
	h := b.holds[jobKey(j)]
	if h != nil && h.generation == j.Generation && pid == 0 && j.DesiredState == backfillmeta.DesiredRunning {
		out.State = h.state
		out.NextAttemptAt = h.until
		if h.lastErr != "" {
			out.LastError = h.lastErr
		}
	}
	b.mu.Unlock()
	if pid == 0 && j.DesiredState == backfillmeta.DesiredRunning && j.NextAttemptAt.After(b.cfg.Now()) {
		out.State, out.NextAttemptAt = j.WaitState, j.NextAttemptAt
		out.LastError = lastError
	}
	return out
}
