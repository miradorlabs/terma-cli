package relay

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

type Stats struct {
	mu       sync.Mutex
	started  time.Time
	counters map[string]int
	blocked  map[string]int
	beat     map[string]int
	backfill func() *HistoryBackfillStats
}

func newStats(backfill func() *HistoryBackfillStats) *Stats {
	return &Stats{started: time.Now(), counters: map[string]int{}, blocked: map[string]int{}, backfill: backfill}
}

func (s *Stats) block(blocker string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.blocked[blocker]; !ok && len(s.blocked) >= 1024 {
		blocker = "overflow"
	}
	s.blocked[blocker] += n
}

func (s *Stats) add(key string, n int) {
	s.mu.Lock()
	s.counters[key] += n
	s.mu.Unlock()
}

const maxUnclassified = 256

func (s *Stats) takeSinceBeat() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	delta := map[string]int{}
	for k, v := range s.counters {
		if n := v - s.beat[k]; n != 0 {
			delta[k] = n
		}
	}
	s.beat = maps.Clone(s.counters)
	return delta
}

func (s *Stats) untake(delta map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, n := range delta {
		s.beat[k] -= n
	}
}

func (s *Stats) unclassified(key string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := "unclassified." + key
	if _, ok := s.counters[name]; !ok {
		distinct := 0
		for k := range s.counters {
			if strings.HasPrefix(k, "unclassified.") {
				distinct++
			}
		}
		if distinct >= maxUnclassified {
			name = "unclassified_overflow"
		}
	}
	s.counters[name] += n
}

func (s *Stats) received(sig Signal, n int)  { s.add("received."+string(sig), n) }
func (s *Stats) forwarded(sig Signal, n int) { s.add("forwarded."+string(sig), n) }
func (s *Stats) dropped(sig Signal, reason string, n int) {
	s.add("dropped."+reason+"."+string(sig), n)
}

type Snapshot struct {
	Since    time.Time      `json:"since"`
	Counters map[string]int `json:"counters"`
	Blocked  map[string]int `json:"blocked,omitempty"`

	HistoryBackfill *HistoryBackfillStats `json:"history_backfill,omitempty"`
}

func (s *Stats) Snapshot() Snapshot {
	s.mu.Lock()
	c := make(map[string]int, len(s.counters))
	maps.Copy(c, s.counters)
	var blocked map[string]int
	if len(s.blocked) > 0 {
		blocked = maps.Clone(s.blocked)
	}
	snap := Snapshot{Since: s.started, Counters: c, Blocked: blocked}
	backfill := s.backfill
	s.mu.Unlock()
	if backfill != nil {
		snap.HistoryBackfill = backfill()
	}
	return snap
}

func (s Snapshot) Keys() []string {
	keys := make([]string, 0, len(s.Counters))
	for k := range s.Counters {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
