package doctor

import (
	"runtime"
	"strings"
	"time"
	"unicode"
)

type History struct {
	Reason      string
	Profile     string
	Stopped     bool
	NextAttempt time.Time
}

func (h History) Check() Check {
	if h.Stopped {
		return Check{Status: Warn, Detail: "paused after a week of refusals: " + h.Reason, Fix: "once the project accepts uploads, run `terma history resume --profile " + quoted(h.Profile) + "`"}
	}
	detail := "refused, will retry"
	if h.NextAttempt.After(time.Now()) {
		detail += " at " + h.NextAttempt.Local().Format(time.Kitchen)
	}
	return Check{Status: Warn, Detail: detail + ": " + h.Reason, Fix: "terma history status --profile " + quoted(h.Profile)}
}

func quoted(profile string) string {
	plain := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r)
	}
	if strings.TrimFunc(profile, plain) == "" {
		return profile
	}
	if runtime.GOOS == "windows" {
		return "'" + strings.ReplaceAll(profile, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(profile, "'", `'\''`) + "'"
}
