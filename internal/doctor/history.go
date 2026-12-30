package doctor

import "time"

type History struct {
	Reason      string
	Stopped     bool
	NextAttempt time.Time
}

func (h History) Check() Check {
	if h.Stopped {
		return Check{Status: Warn, Detail: "paused after a week of refusals: " + h.Reason, Fix: "once the project accepts uploads, run `terma history resume`"}
	}
	detail := "refused, will retry"
	if h.NextAttempt.After(time.Now()) {
		detail += " at " + h.NextAttempt.Local().Format(time.Kitchen)
	}
	return Check{Status: Warn, Detail: detail + ": " + h.Reason, Fix: "terma history status"}
}
