package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/history"
)

const (
	// maxActiveWindowDays bounds --active-window (100 years, well inside time.Duration's ~292 years).
	maxActiveWindowDays = 100 * 365
	maxActiveWindow     = maxActiveWindowDays * 24 * time.Hour
)

// The error codes a --json-stream run reports, each with an exit code of its own.
const (
	historyErrUploadRunning = "upload_running" // another upload holds this profile's lock
	historyErrNotSetUp      = "not_set_up"     // no `terma setup` yet, or set up for another account
	historyErrSignedOut     = "signed_out"     // not signed in, or the sign-in was lost or retired
	historyErrFailed        = "failed"         // anything else; exit code 1
)

// historyError is a failure of `terma history upload` with its --json-stream code. Its
// message is the one text mode prints.
type historyError struct {
	code string
	exit int
	err  error
}

func (e *historyError) Error() string { return e.err.Error() }
func (e *historyError) Unwrap() error { return e.err }

// historyErrorOf is err's code and exit code.
func historyErrorOf(err error) (code string, exit int) {
	if he, ok := errors.AsType[*historyError](err); ok {
		return he.code, he.exit
	}
	return historyErrFailed, 1
}

// parseHistorySince parses --since as a positive relative window (e.g. 90d, 24h) or an
// absolute date/timestamp (2006-01-02 or RFC3339).
func parseHistorySince(spec string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return time.Time{}, errors.New("--since cannot be empty")
	}
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		days, err := strconv.Atoi(s[:len(s)-1])
		if err != nil || days <= 0 {
			return time.Time{}, fmt.Errorf("invalid --since %q: expected a positive number of days (e.g. 90d)", spec)
		}
		return now.Add(-time.Duration(days) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("invalid --since %q: duration must be positive", spec)
		}
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid --since %q: use a duration like 90d or 48h, or a date like 2026-08-01", spec)
}

// parseHistoryActiveWindow parses --active-window as a non-negative whole-second window
// (1h, 90m, 30s, 2d, or 0) up to maxActiveWindow. Decimal values (e.g. 1.5h) and
// non-whole-second durations are refused so active_window_seconds is always exact.
func parseHistoryActiveWindow(spec string) (time.Duration, error) {
	s := strings.TrimSpace(spec)
	if strings.Contains(s, ".") {
		return 0, fmt.Errorf("invalid --active-window %q: decimals are not supported; use whole units like 90m or 30s", spec)
	}
	var (
		d  time.Duration
		ok bool
	)
	if days, found := strings.CutSuffix(s, "d"); found && days != "" {
		if n, err := strconv.Atoi(days); err == nil {
			if n < 0 {
				return 0, fmt.Errorf("invalid --active-window %q: the window cannot be negative", spec)
			}
			if n > maxActiveWindowDays {
				return 0, fmt.Errorf("invalid --active-window %q: exceeds maximum of %dd", spec, maxActiveWindowDays)
			}
			d, ok = time.Duration(n)*24*time.Hour, true
		}
	} else if parsed, err := time.ParseDuration(s); err == nil {
		d, ok = parsed, true
	}
	switch {
	case !ok:
		return 0, fmt.Errorf("invalid --active-window %q: use whole units like 1h, 90m, 2d, or 0 to skip none", spec)
	case d < 0:
		return 0, fmt.Errorf("invalid --active-window %q: the window cannot be negative", spec)
	case d > maxActiveWindow:
		return 0, fmt.Errorf("invalid --active-window %q: exceeds maximum of %dd", spec, maxActiveWindowDays)
	case d%time.Second != 0:
		return 0, fmt.Errorf("invalid --active-window %q: must be whole seconds (e.g. 1h, 90m, 30s, or 0)", spec)
	}
	return d, nil
}

// historyUsageError reports arguments `history upload` does not take. A --json-stream run
// ends with an error line, as every other failure of one does. Flags are read up to the
// one refused, so --json-stream after it is looked for in the process's arguments.
func historyUsageError(cmd *cobra.Command, jsonStream bool, err error) error {
	if !jsonStream && !argsAskForJSONStream(cmd.Flags(), os.Args[1:]) {
		return err
	}
	restoreSIGPIPE := ignoreStreamSIGPIPE()
	s := newHistoryStream(cmd.Context(), cmd.OutOrStdout(), nil)
	defer func() {
		if !s.gaveUp || s.w != os.Stdout {
			restoreSIGPIPE()
		}
	}()
	ret := s.fail(cmd.ErrOrStderr(), err)
	s.close()
	return s.exitError(ret)
}

// argsAskForJSONStream reports whether args set --json-stream as a flag: not as the value of
// another of flags' flags that takes one, and not set to false.
func argsAskForJSONStream(flags *pflag.FlagSet, args []string) bool {
	// takesValue reports whether the flag a names reads the next argument as its value.
	takesValue := func(a string) bool {
		var f *pflag.Flag
		switch {
		case strings.Contains(a, "="):
			return false
		case strings.HasPrefix(a, "--"):
			f = flags.Lookup(a[2:])
		case len(a) == 2 && a[0] == '-':
			f = flags.ShorthandLookup(a[1:])
		}
		return f != nil && f.NoOptDefVal == ""
	}
	asked := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return asked
		case a == "--json-stream":
			asked = true
		case strings.HasPrefix(a, "--json-stream="):
			v, err := strconv.ParseBool(strings.TrimPrefix(a, "--json-stream="))
			asked = err == nil && v
		case takesValue(a):
			i++
		}
	}
	return asked
}

func checkStreamSignIn(dir, profile string) error {
	ident, err := auth.LoadIdentity(dir, profile)
	if errors.Is(err, auth.ErrNotLoggedIn) {
		return &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: err}
	}
	if err != nil {
		return err
	}
	if !ident.RetiredAt.IsZero() {
		return &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: auth.ErrSignInRetired}
	}
	cred, err := auth.LoadCredential(dir, profile)
	if errors.Is(err, auth.ErrNotLoggedIn) {
		return &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: err}
	}
	if err != nil {
		return err
	}
	if !cred.RetiredAt.IsZero() {
		return &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: auth.ErrSignInRetired}
	}
	return nil
}

// confirmSignInLost re-reads the profile's stored sign-in before reporting signed_out.
// A replacement valid sign-in, another account, or an environment mismatch returns nil so
// it is not misclassified as a lost sign-in.
func confirmSignInLost(dir, profile, authURL string) func(context.Context, string) error {
	return func(_ context.Context, account string) error {
		ident, err := auth.LoadIdentity(dir, profile)
		if errors.Is(err, auth.ErrNotLoggedIn) {
			return &history.SignInLostError{Err: auth.ErrNotLoggedIn}
		}
		if err != nil {
			return nil
		}
		if account == "" {
			return &history.SignInLostError{Err: auth.ErrNotLoggedIn}
		}
		if auth.AccountKey(ident.AuthURL, ident.UserID) != account || ident.CheckEnvironment(authURL) != nil {
			return nil
		}
		if !ident.RetiredAt.IsZero() {
			return &history.SignInRetiredError{Detail: auth.ErrSignInRetired.Error()}
		}
		cred, err := auth.LoadCredential(dir, profile)
		if errors.Is(err, auth.ErrNotLoggedIn) {
			return &history.SignInLostError{Err: err}
		}
		if err == nil && !cred.RetiredAt.IsZero() {
			return &history.SignInRetiredError{Detail: auth.ErrSignInRetired.Error()}
		}
		return nil
	}
}
