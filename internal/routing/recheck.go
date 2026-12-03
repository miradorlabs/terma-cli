package routing

import "time"

type Destination struct {
	EnrollmentID string
	Location     Location
}

type Verdict string

const (
	SendNow Verdict = "send"
	Wait    Verdict = "wait"
	Discard Verdict = "drop"
)

func (r *Router) Recheck(d Destination, now time.Time) (Verdict, Decision) {
	if d.EnrollmentID == "" {
		return Discard, Decision{Outcome: Drop}
	}
	t := r.s.team(d.EnrollmentID)
	if t == nil {
		return Discard, Decision{Outcome: Drop}
	}
	st := t.StateAt(now)
	if st == Contradicted {
		return Wait, Decision{Outcome: Hold, EnrollmentID: d.EnrollmentID, Reason: ReasonBlocked, Blocked: st}
	}
	if st == Refused && !t.Personal {
		return Discard, Decision{Outcome: Hold, EnrollmentID: d.EnrollmentID, Reason: ReasonBlocked, Blocked: st}
	}
	got := r.Route(d.Location, now)
	if p, ok := r.s.unknownTarget(); ok && got.Outcome == Hold && got.Reason == ReasonUnknown && !d.Location.Narrow &&
		p.EnrollmentID == d.EnrollmentID {
		got = Decision{Outcome: Hold, EnrollmentID: d.EnrollmentID, Reason: ReasonBlocked, Blocked: st}
	}
	if _, ok := r.s.Default(); !ok && r.s.PersonLane() && got.Outcome == Hold && got.EnrollmentID == "" {
		return Wait, got
	}
	switch {
	case got.EnrollmentID != d.EnrollmentID:
		return Discard, got
	case got.Outcome == Send:
		return SendNow, got
	case got.Outcome == Hold:
		return Wait, got
	}
	return Discard, got
}
