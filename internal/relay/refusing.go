package relay

import (
	"time"

	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	stuckAttempts = 5
	refusedRetry  = time.Hour
	maxRefusals   = 24
)

type refusedEntry struct {
	refusals int
	tried    time.Time
	next     time.Time
}

func (s *sender) waitsLocked(e entry, now time.Time) bool {
	p := s.refused[e.name]
	return p != nil && now.Before(p.next)
}

func (s *sender) wasRefused(e entry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused[e.name] != nil
}

func (s *sender) apart(entries []entry) []entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, e := range entries {
		if s.refused[e.name] != nil {
			return entries[:max(i, 1)]
		}
	}
	return entries
}

func (s *sender) stepOver(e entry) (refusals int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	p := s.refused[e.name]
	if p == nil {
		if s.refused == nil {
			s.refused = map[string]*refusedEntry{}
		}
		p = &refusedEntry{}
		s.refused[e.name] = p
	} else if s.lastSent.After(p.tried) {
		p.refusals++
	}
	p.tried, p.next = now, now.Add(refusedRetry)
	return p.refusals
}

func (s *sender) delivered() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastSent = time.Now()
	for _, p := range s.refused {
		if p.refusals == 0 {
			p.next = time.Time{}
		}
	}
}

func (s *sender) retryOldestSuspect() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var oldest *refusedEntry
	for _, q := range s.queue {
		for _, e := range q {
			if p := s.refused[e.name]; p != nil && p.refusals == 0 && now.Before(p.next) && (oldest == nil || p.tried.Before(oldest.tried)) {
				oldest = p
			}
		}
	}
	if oldest == nil {
		return false
	}
	oldest.next = time.Time{}
	return true
}

func (s *sender) setAside(e entry, detail string) {
	s.r.stats.dropped(e.signal, "upstream_"+detail, e.records)
	s.r.recordLosses(map[string]int{sendas.LostRefused: e.records}, s.r.opts.Now())
	s.r.warnf("upstream %s refused %d %s: %s; set aside", s.name, e.records, e.signal, detail)
	s.buryFile(e)
}
