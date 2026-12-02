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
	ReasonNoDefault         Reason = "no_default"
)

type Decision struct {
	Outcome      Outcome
	EnrollmentID string
	Entry        string
	Reason       Reason
	Blocked      TeamState
}

type Router struct {
	s     State
	teams []compiled
}

type compiled struct {
	exact map[string]Entry
	wild  []Entry
}

func NewRouter(s State) *Router {
	s.Teams = slices.Clone(s.Teams)
	r := &Router{s: s, teams: make([]compiled, len(s.Teams))}
	for i, t := range s.Teams {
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
		r.teams[i] = c
	}
	return r
}

func (r *Router) match(i int, repo string) (Entry, bool) {
	if e, ok := r.teams[i].exact[repo]; ok {
		return e, true
	}
	for _, e := range r.teams[i].wild {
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
	p, ok := r.s.unknownTarget()
	switch {
	case !ok || loc.Narrow:
		return Decision{Outcome: Hold, Reason: ReasonUnknown}
	case p.StateAt(now) != Active:
		return Decision{Outcome: Hold, EnrollmentID: p.EnrollmentID, Reason: ReasonBlocked, Blocked: p.StateAt(now)}
	}
	return Decision{Outcome: Send, EnrollmentID: p.EnrollmentID, Reason: ReasonUnknownToPersonal}
}

func (r *Router) repository(repo string, now time.Time) Decision {
	best, bestEntry := -1, Entry{}
	for i, t := range r.s.Teams {
		if t.Personal || t.refused() {
			continue
		}
		e, ok := r.match(i, repo)
		if !ok {
			continue
		}
		if best < 0 || newer(t.Policy, r.s.Teams[best].Policy) {
			best, bestEntry = i, e
		}
	}
	if best < 0 {
		return r.personal(repo, now)
	}
	t := r.s.Teams[best]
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
	none := Decision{Outcome: Drop, Reason: ReasonNoMatch}
	if r.s.PersonLane() {
		none = Decision{Outcome: Hold, Reason: ReasonNoDefault}
	}
	p, ok := r.s.confirmedDefault()
	if !ok {
		return none
	}
	last := len(r.s.Teams) - 1
	d := Decision{Outcome: Send, EnrollmentID: p.EnrollmentID, Reason: ReasonPersonal}
	if !p.collectsEverything() {
		e, ok := r.match(last, repo)
		if repo == "" || !ok {
			return none
		}
		d.Entry = e.Raw
	}
	if st := p.StateAt(now); st != Active {
		d.Outcome, d.Reason, d.Blocked = Hold, ReasonBlocked, st
	}
	return d
}

func UnknownToPersonal(s State, now time.Time) bool { return s.unknownToPersonal(now) }

func TakesUnplaced(s State) bool {
	_, ok := s.unknownTarget()
	return ok || s.PersonLane()
}

func (s State) defaultTeam() (Team, bool) {
	last := len(s.Teams) - 1
	if last < 0 || !s.Teams[last].Personal {
		return Team{}, false
	}
	return s.Teams[last], true
}

func DefaultTeam(s State) (Team, bool) { return s.defaultTeam() }

func ConfirmedDefault(s State) (Team, bool) { return s.confirmedDefault() }

func (s State) confirmedDefault() (Team, bool) {
	p, ok := s.defaultTeam()
	return p, ok && (p.Policy.Default || !s.PersonLane())
}

func (s State) unknownTarget() (Team, bool) {
	p, ok := s.confirmedDefault()
	return p, ok && p.collectsEverything()
}

func (s State) unknownToPersonal(now time.Time) bool {
	p, ok := s.unknownTarget()
	return ok && p.StateAt(now) == Active
}
