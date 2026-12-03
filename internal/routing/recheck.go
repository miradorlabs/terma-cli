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
	t := r.s.project(d.EnrollmentID)
	if t == nil {
		return Discard, Decision{Outcome: Drop}
	}
	st := t.StateAt(now)
	if st == Refused {
		return Discard, Decision{Outcome: Hold, EnrollmentID: d.EnrollmentID, Reason: ReasonBlocked, Blocked: st}
	}
	got := r.Route(d.Location, now)
	if got.Outcome == Hold && got.Reason == ReasonUnknown && !d.Location.Narrow &&
		r.s.unknownToPersonalEligible() && r.s.Projects[0].EnrollmentID == d.EnrollmentID {
		got = Decision{Outcome: Hold, EnrollmentID: d.EnrollmentID, Reason: ReasonBlocked, Blocked: st}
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
