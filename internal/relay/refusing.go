package relay

import "time"

const (
	stuckAttempts = 5
	refusedRetry  = time.Hour
	probeEvery    = 5 * time.Minute
	earlySaveTime = 100 * time.Millisecond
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
	p := s.refused[e.name]
	return p != nil && now.Before(p.next)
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

func (s *sender) settledLocked(e entry, now time.Time) bool {
	return s.waitsLocked(e, now) && s.refused[e.name].alone
}

func (s *sender) wasRefused(e entry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused[e.name] != nil
}

func (s *sender) withoutRefused(entries []entry) []entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, e := range entries {
		if s.refused[e.name] != nil {
			return entries[:max(i, 1)]
		}
	}
	return entries
}

func (s *sender) stepAside(e entry) (alone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	p := s.refused[e.name]
	if p == nil {
		if s.refused == nil {
			s.refused = map[string]*refusedEntry{}
			s.probed = now
		}
		p = &refusedEntry{entry: e}
		s.refused[e.name] = p
	} else {
		p.alone = p.alone || s.accepted[e.signal].After(p.tried)
	}
	p.tried, p.next = now, now.Add(refusedRetry)
	return p.alone
}

func (s *sender) delivered(sig Signal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accepted == nil {
		s.accepted = map[Signal]time.Time{}
	}
	s.accepted[sig] = time.Now()
	for _, p := range s.refused {
		if p.signal == sig && !p.alone {
			p.next = time.Time{}
		}
	}
}

func (s *sender) retryOldestRefused(quiet time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if now.Sub(s.probed) < quiet {
		return false
	}
	var oldest *refusedEntry
	for _, p := range s.refused {
		if !p.alone && now.Before(p.next) && (oldest == nil || p.tried.Before(oldest.tried)) {
			oldest = p
		}
	}
	if oldest == nil {
		return false
	}
	oldest.next, s.probed = time.Time{}, now
	return true
}
