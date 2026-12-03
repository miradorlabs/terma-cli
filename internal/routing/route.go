package routing

import (
	"cmp"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

type LocationKind string

const (
	Unknown    LocationKind = "unknown"
	OutsideGit LocationKind = "outside_git"
	Repository LocationKind = "repository"
)

type Location struct {
	Kind       LocationKind
	Repository string
	Narrow     bool
}

type Outcome string

const (
	Send Outcome = "send"
	Hold Outcome = "hold"
	Drop Outcome = "drop"
)

type Reason string

const (
	ReasonMatched           Reason = "matched"
	ReasonPersonal          Reason = "personal"
	ReasonUnknownToPersonal Reason = "unknown_to_personal"
	ReasonBlocked           Reason = "blocked"
	ReasonUnknown           Reason = "unknown"
	ReasonNoMatch           Reason = "no_match"
)

type Decision struct {
	Outcome      Outcome
	EnrollmentID string
	Entry        string
	Reason       Reason
	Blocked      ProjectState
}

type Router struct {
	s        State
	projects []compiled
}

type compiled struct {
	exact map[string]Entry
	wild  []Entry
}

func NewRouter(s State) *Router {
	s.Projects = slices.Clone(s.Projects)
	r := &Router{s: s, projects: make([]compiled, len(s.Projects))}
	for i, t := range s.Projects {
		c := compiled{exact: map[string]Entry{}}
		if !t.Policy.Global() && !t.Policy.Unset {
			for _, raw := range t.Policy.Repositories {
				e, ok := ParseEntry(raw, t.Policy.Wildcards)
				switch {
				case !ok:
				case e.Wildcard():
					c.wild = append(c.wild, e)
				case c.exact[e.Key()].Raw == "":
					c.exact[e.Key()] = e
				}
			}
			slices.SortStableFunc(c.wild, func(a, b Entry) int { return cmp.Compare(b.Fixed(), a.Fixed()) })
		}
		r.projects[i] = c
	}
	return r
}

func (r *Router) match(i int, repo string) (Entry, bool) {
	if e, ok := r.projects[i].exact[repo]; ok {
		return e, true
	}
	for _, e := range r.projects[i].wild {
		if e.Matches(repo) {
			return e, true
		}
	}
	return Entry{}, false
}

func (r *Router) Route(loc Location, now time.Time) Decision {
	switch loc.Kind {
	case OutsideGit:
		return r.personal("", now)
	case Repository:
		if repo := Normalize(loc.Repository); config.IsRepositoryKey(repo) {
			return r.repository(repo, now)
		}
		loc.Narrow = true
	}
	if !loc.Narrow && r.s.unknownToPersonal(now) {
		return Decision{Outcome: Send, EnrollmentID: r.s.Projects[0].EnrollmentID, Reason: ReasonUnknownToPersonal}
	}
	return Decision{Outcome: Hold, Reason: ReasonUnknown}
}

func (r *Router) repository(repo string, now time.Time) Decision {
	best, bestEntry := -1, Entry{}
	for i, t := range r.s.Projects {
		if t.Personal || t.refused() {
			continue
		}
		e, ok := r.match(i, repo)
		if !ok {
			continue
		}
		if best < 0 || newer(t.Policy, r.s.Projects[best].Policy) {
			best, bestEntry = i, e
		}
	}
	if best < 0 {
		return r.personal(repo, now)
	}
	t := r.s.Projects[best]
	d := Decision{Outcome: Send, EnrollmentID: t.EnrollmentID, Entry: bestEntry.Raw, Reason: ReasonMatched}
	if st := t.StateAt(now); st != Active {
		d.Outcome, d.Reason, d.Blocked = Hold, ReasonBlocked, st
	}
	return d
}

func newer(a, b config.Policy) bool {
	switch {
	case a.UpdatedAt.IsZero():
		return false
	case b.UpdatedAt.IsZero():
		return true
	}
	return a.UpdatedAt.After(b.UpdatedAt)
}

func (r *Router) personal(repo string, now time.Time) Decision {
	last := len(r.s.Projects) - 1
	if last < 0 || !r.s.Projects[last].Personal {
		return Decision{Outcome: Drop, Reason: ReasonNoMatch}
	}
	p := r.s.Projects[last]
	d := Decision{Outcome: Send, EnrollmentID: p.EnrollmentID, Reason: ReasonPersonal}
	if !p.collectsEverything() {
		e, ok := r.match(last, repo)
		if repo == "" || !ok {
			return Decision{Outcome: Drop, Reason: ReasonNoMatch}
		}
		d.Entry = e.Raw
	}
	if st := p.StateAt(now); st != Active {
		d.Outcome, d.Reason, d.Blocked = Hold, ReasonBlocked, st
	}
	return d
}

func UnknownToPersonal(s State, now time.Time) bool { return s.unknownToPersonal(now) }

func (s State) unknownToPersonalEligible() bool {
	return len(s.Projects) == 1 && s.Projects[0].collectsEverything()
}

func (s State) unknownToPersonal(now time.Time) bool {
	return s.unknownToPersonalEligible() && s.Projects[0].StateAt(now) == Active
}
