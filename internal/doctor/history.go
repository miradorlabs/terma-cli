package doctor

import (
	"fmt"
	"time"
)

type History struct {
	Reason           string
	Waiting, Stopped int
	NextAttempt      time.Time
	Restart          string
}

func (h History) Check() Check {
	stopped := "stopped after a week of refusals"
	if h.Waiting == 0 {
		return Check{Status: Warn, Detail: stopped + ": " + h.reason(h.Stopped), Fix: h.restart()}
	}
	detail := "refused, will retry"
	if !h.NextAttempt.IsZero() {
		detail += " at " + h.NextAttempt.Local().Format(time.Kitchen)
	}
	detail += ": " + h.reason(h.Waiting)
	if h.Stopped == 0 {
		return Check{Status: Warn, Detail: detail, Fix: "terma history status"}
	}
	return Check{Status: Warn, Detail: fmt.Sprintf("%s; %d more project(s) %s", detail, h.Stopped, stopped), Fix: h.restart()}
}

func (h History) reason(projects int) string {
	if projects > 1 {
		return fmt.Sprintf("%s (and %d more project(s))", h.Reason, projects-1)
	}
	return h.Reason
}

func (h History) restart() string {
	return "once the project accepts uploads, run `" + h.Restart + "`"
}
