package doctor

import "time"

type History struct {
	Reason      string
	NextAttempt time.Time
}

func (h History) Check() Check {
	if h.NextAttempt.IsZero() {
		return Check{Status: Warn, Detail: "stopped after a week of refusals: " + h.Reason, Fix: "run the same `terma history upload` command again, with the options you gave it before"}
	}
	return Check{Status: Warn, Detail: "refused, tried again at " + h.NextAttempt.Local().Format(time.Kitchen) + ": " + h.Reason, Fix: "terma history status"}
}
