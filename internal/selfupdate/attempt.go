package selfupdate

import (
	"errors"
	"fmt"
	"time"
)

type Attempt struct {
	AttemptAt       time.Time `json:"attempt_at"`
	Attempted       string    `json:"attempted,omitempty"`
	AttemptedBy     string    `json:"attempted_by,omitempty"`
	Retries         int       `json:"retries,omitempty"`
	Failure         string    `json:"failure,omitempty"`
	Stopped         bool      `json:"stopped,omitempty"`
	Unfinished      bool      `json:"unfinished,omitempty"`
	Interrupted     time.Time `json:"interrupted,omitzero"`
	InterruptedLast time.Time `json:"interrupted_last,omitzero"`
}

const landSlack = time.Minute

func (a *Attempt) begin(release, running string, now time.Time) {
	retries, first, last := a.Retries, a.Interrupted, a.InterruptedLast
	if a.Attempted != release {
		retries, first, last = 0, time.Time{}, time.Time{}
	} else if a.Unfinished {
		retries++
	}
	*a = Attempt{AttemptAt: now, Attempted: release, AttemptedBy: running, Unfinished: true, Retries: retries, Interrupted: first, InterruptedLast: last}
}

func (a *Attempt) installed() {
	a.Retries, a.Failure, a.Stopped, a.Unfinished = 0, "", false, false
	a.Interrupted, a.InterruptedLast = time.Time{}, time.Time{}
}

func (a *Attempt) behind(manager, installed string) {
	a.Unfinished = false
	a.Retries, a.Failure = a.Retries+1, fmt.Sprintf("%s installed terma %s, not %s yet", manager, installed, a.Attempted)
}

func (a *Attempt) stopped(leftRunning bool) {
	a.Stopped, a.Unfinished = true, false
	if !leftRunning {
		return
	}
	if a.Interrupted.IsZero() {
		a.Interrupted = a.AttemptAt
	}
	a.InterruptedLast = a.AttemptAt
}

func (a *Attempt) failed(err error) {
	a.Unfinished = false
	switch {
	case errors.Is(err, ErrReplaced):
		*a = Attempt{}
	case retrySoon(err):
		a.Retries, a.Failure = a.Retries+1, err.Error()
	default:
		a.Retries, a.Failure = 0, err.Error()
	}
}

func (a *Attempt) byHand() {
	a.Interrupted, a.InterruptedLast = time.Time{}, time.Time{}
}

func (a Attempt) held(latest, running string, now time.Time) bool {
	return a.Attempted == latest && !a.Stopped && now.Before(a.Retry()) && !Newer(a.AttemptedBy, running)
}

func (a Attempt) Retry() time.Time {
	if a.Unfinished {
		return a.AttemptAt.Add(retryAfter(a.Retries + 1))
	}
	if a.Retries > 0 {
		return a.AttemptAt.Add(retryAfter(a.Retries))
	}
	return a.AttemptAt.Add(AttemptInterval)
}

func (a Attempt) landed(current string, installedAt time.Time) bool {
	return !a.Interrupted.IsZero() && a.Attempted == current && Newer(a.AttemptedBy, current) &&
		!installedAt.Before(a.Interrupted.Add(-landSlack)) && installedAt.Before(a.InterruptedLast.Add(UpgradeTimeout+landSlack))
}

func retrySoon(err error) bool {
	return errors.Is(err, ErrNotOffered) || errors.Is(err, ErrBusy) || errors.Is(err, errInterrupted)
}
