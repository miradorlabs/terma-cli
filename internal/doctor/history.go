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
	SignIn      bool
	NextAttempt time.Time
}

func (h History) Check() Check {
	if h.Stopped {
		return Check{Status: Warn, Detail: "paused after a week of refusals: " + h.Reason, Fix: "once the project accepts uploads, run `terma history resume --profile " + quoted(h.Profile) + "`"}
	}
	if h.SignIn {
		return Check{Status: Warn, Detail: "refused, and waiting for a sign-in: " + h.Reason, Fix: "run `terma setup --profile " + quoted(h.Profile) + "`"}
	}
	detail := "refused, will retry"
	if h.NextAttempt.After(time.Now()) {
		at, layout := h.NextAttempt.Local(), time.Kitchen
		if at.YearDay() != time.Now().YearDay() {
			layout = "Jan 2 " + time.Kitchen
		}
		detail += " at " + at.Format(layout)
	}
	return Check{Status: Warn, Detail: detail + ": " + h.Reason, Fix: "terma history status --profile " + quoted(h.Profile)}
}

var powerShellQuotes = strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’", "‚", "‚‚", "‛", "‛‛")

func quoted(profile string) string {
	plain := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r)
	}
	if strings.TrimFunc(profile, plain) == "" {
		return profile
	}
	if runtime.GOOS == "windows" {
		return "'" + powerShellQuotes.Replace(profile) + "'"
	}
	return "'" + strings.ReplaceAll(profile, "'", `'\''`) + "'"
}
