package doctor

import (
	"fmt"
	"time"
)

type History struct {
	Reason      string
	Others      int
	Stopped     bool
	NextAttempt time.Time
	Restart     string
}

func (h History) Check() Check {
	reason := h.Reason
	if h.Others > 0 {
		reason += fmt.Sprintf(" (and %d more project(s))", h.Others)
	}
	if h.Stopped {
		return Check{Status: Warn, Detail: "stopped after a week of refusals: " + reason, Fix: "once the project accepts uploads, run `" + h.Restart + "`"}
	}
	retry := "refused, will retry"
	if !h.NextAttempt.IsZero() {
		retry += " at " + h.NextAttempt.Local().Format(time.Kitchen)
	}
	return Check{Status: Warn, Detail: retry + ": " + reason, Fix: "terma history status"}
}
