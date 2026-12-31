package relay

import "time"

const (
	stuckAttempts = 5
	refusedRetry  = time.Hour
	probeEvery    = 5 * time.Minute
	pauseAfter    = 3
	lastHours     = 2 * time.Hour
)

type refusedEntry struct {
	entry
	tried, next time.Time
	alone       bool
}

func (s *sender) readyLocked(q []entry, limit int, now time.Time) (ready []entry) {
	for _, e := range q {
		if len(ready) == limit {
			break
		}
		if !s.waitsLocked(e, now) {
			ready = append(ready, e)
		}
	}
	return ready
}

func (s *sender) waitsLocked(e entry, now time.Time) bool {
	if p := s.refused[e.name]; p != nil {
		return now.Before(p.next)
	}
	return now.Before(s.paused[e.signal]) && now.Before(lastTry(e))
}

func (s *sender) deferred() (waiting []entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, p := range s.refused {
		if now.Before(p.next) {
			waiting = append(waiting, p.entry)
		}
	}
	return waiting
}

func (s *sender) wasRefused(e entry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused[e.name] != nil
}

func (s *sender) expiring() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.queue {
		if len(q) > 0 && !time.Now().Before(lastTry(q[0])) {
			return true
		}
	}
	return false
}

func (s *sender) withoutRefused(entries []entry) []entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(entries) == 0 || !time.Now().Before(lastTry(entries[0])) {
		return entries
	}
	if s.unconfirmedLocked(entries[0].signal) >= pauseAfter {
		return entries[:1]
	}
	for i, e := range entries {
		if s.refused[e.name] != nil {
			return entries[:max(i, 1)]
		}
	}
	return entries
}

func lastTry(e entry) time.Time { return e.received().Add(maxOutboxAge - lastHours) }

func (s *sender) stepAside(e entry) (alone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	p := s.refused[e.name]
	if p == nil {
		if s.refused == nil {
			s.refused, s.probed = map[string]*refusedEntry{}, map[Signal]time.Time{}
		}
		if s.probed[e.signal].IsZero() {
			s.probed[e.signal] = now
		}
		p = &refusedEntry{entry: e}
		s.refused[e.name] = p
	} else {
		p.alone = p.alone || s.accepted[e.signal].After(p.tried)
	}
	p.tried, p.next = now, lastTry(e)
	if hourly := now.Add(refusedRetry); p.alone && hourly.Before(p.next) {
		p.next = hourly
	}
	if !p.alone && s.unconfirmedLocked(e.signal) >= pauseAfter {
		if s.paused == nil {
			s.paused = map[Signal]time.Time{}
		}
		s.paused[e.signal] = now.Add(probeEvery)
	}
	return p.alone
}

func (s *sender) failing(sig Signal) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unconfirmedLocked(sig) >= pauseAfter
}

func (s *sender) unconfirmedLocked(sig Signal) (n int) {
	for _, p := range s.refused {
		if p.signal == sig && !p.alone {
			n++
		}
	}
	return n
}

func (s *sender) delivered(sig Signal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accepted == nil {
		s.accepted = map[Signal]time.Time{}
	}
	s.accepted[sig] = time.Now()
	delete(s.paused, sig)
	for _, p := range s.refused {
		if p.signal == sig && !p.alone {
			p.next = time.Time{}
		}
	}
}

func (s *sender) idleQuiet() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, at := range s.accepted {
		if time.Since(at) < maxBackoff {
			return probeEvery
		}
	}
	return 0
}

func (s *sender) retryOldestRefused(quiet time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if quiet == 0 && len(s.paused) > 0 {
		s.paused = nil
		return true
	}
	var oldest *refusedEntry
	for _, p := range s.refused {
		if !p.alone && now.Before(p.next) && now.Sub(s.probed[p.signal]) >= quiet && (oldest == nil || p.tried.Before(oldest.tried)) {
			oldest = p
		}
	}
	if oldest == nil {
		return false
	}
	oldest.next, s.probed[oldest.signal] = time.Time{}, now
	return true
}
