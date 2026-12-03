package relay

import (
	"slices"
	"strings"
)

func (s *sender) push(e entry) {
	s.mu.Lock()
	q := s.queue[e.signal]
	i, _ := slices.BinarySearchFunc(q, e, func(a, b entry) int { return strings.Compare(a.name, b.name) })
	s.queue[e.signal] = slices.Insert(q, i, e)
	s.mu.Unlock()
}

func (s *sender) recover(entries []entry) []entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	known := map[string]bool{}
	for _, q := range s.queue {
		for _, e := range q {
			known[e.name] = true
		}
	}
	var added []entry
	for _, e := range entries {
		if !known[e.name] {
			s.queue[e.signal] = append(s.queue[e.signal], e)
			added = append(added, e)
		}
	}
	for sig := range s.queue {
		slices.SortFunc(s.queue[sig], func(a, b entry) int { return strings.Compare(a.name, b.name) })
	}
	return added
}

func (s *sender) next(limit int) []entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var head []entry
	for _, q := range s.queue {
		if len(q) > 0 && (head == nil || q[0].name < head[0].name) {
			head = q
		}
	}
	return slices.Clone(head[:min(limit, len(head))])
}

func (s *sender) forget(batch []entry) {
	if len(batch) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	gone := make(map[string]bool, len(batch))
	for _, e := range batch {
		gone[e.name] = true
	}
	for sig, q := range s.queue {
		n := 0
		for n < len(q) && gone[q[n].name] {
			n++
		}
		q = q[n:]
		if n < len(batch) {
			q = slices.DeleteFunc(q, func(e entry) bool { return gone[e.name] })
		}
		if len(q) == 0 {
			q = nil
		}
		s.queue[sig] = q
	}
}
