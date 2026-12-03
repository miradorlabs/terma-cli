package routing

import "slices"

type Overlap struct {
	Entry         string
	Winner, Other Team
}

func Order(s State) []Team {
	var out []Team
	for _, t := range s.Teams {
		if !t.Personal && !t.refused() {
			out = append(out, t)
		}
	}
	slices.SortStableFunc(out, func(a, b Team) int {
		switch {
		case newer(a.Policy, b.Policy):
			return -1
		case newer(b.Policy, a.Policy):
			return 1
		}
		return 0
	})
	if n := len(s.Teams); n > 0 && s.Teams[n-1].Personal {
		out = append(out, s.Teams[n-1])
	}
	return out
}

func Overlaps(s State) []Overlap {
	order := Order(s)
	rank := func(t Team) int {
		return slices.IndexFunc(order, func(o Team) bool { return o.EnrollmentID == t.EnrollmentID })
	}
	var out []Overlap
	for i, a := range s.Teams {
		for j := i + 1; j < len(s.Teams); j++ {
			b := s.Teams[j]
			if a.Personal || b.Personal || a.refused() || b.refused() {
				continue
			}
			winner, other := a, b
			if rank(b) < rank(a) {
				winner, other = b, a
			}
			for _, ea := range entries(a) {
				for _, eb := range entries(b) {
					if !ea.Overlaps(eb) {
						continue
					}
					narrow := ea
					if eb.Wildcard() == ea.Wildcard() && eb.Fixed() > ea.Fixed() || ea.Wildcard() && !eb.Wildcard() {
						narrow = eb
					}
					o := Overlap{Entry: narrow.Raw, Winner: winner, Other: other}
					if !outranked(order[:rank(winner)], narrow) && !slices.ContainsFunc(out, o.same) {
						out = append(out, o)
					}
				}
			}
		}
	}
	return out
}

func (o Overlap) same(v Overlap) bool {
	return o.Entry == v.Entry && o.Winner.EnrollmentID == v.Winner.EnrollmentID && o.Other.EnrollmentID == v.Other.EnrollmentID
}

func outranked(first []Team, e Entry) bool {
	for _, t := range first {
		for _, te := range entries(t) {
			if te.Contains(e) {
				return true
			}
		}
	}
	return false
}

func entries(t Team) []Entry {
	if t.Policy.Global() || t.Policy.Unset {
		return nil
	}
	var out []Entry
	for _, raw := range t.Policy.Repositories {
		if e, ok := ParseEntry(raw, t.Policy.Wildcards); ok {
			out = append(out, e)
		}
	}
	return out
}
