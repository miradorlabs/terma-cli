package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const historySinceAll = "all"

const (
	fullHistoryWindow   = 3650 * 24 * time.Hour
	maxActiveWindowDays = 100 * 365
	maxActiveWindow     = maxActiveWindowDays * 24 * time.Hour
)

const (
	historyErrUploadRunning = "upload_running"
	historyErrNotSetUp      = "not_set_up"
	historyErrSignedOut     = "signed_out"
	historyErrFailed        = "failed"
)

type historyError struct {
	code string
	exit int
	err  error
}

func (e *historyError) Error() string { return e.err.Error() }
func (e *historyError) Unwrap() error { return e.err }

func historyErrorOf(err error) (code string, exit int) {
	if he, ok := errors.AsType[*historyError](err); ok {
		return he.code, he.exit
	}
	return historyErrFailed, 1
}

func fullHistorySelection(spec string, since, now time.Time) bool {
	return since.IsZero() || strings.HasSuffix(strings.TrimSpace(spec), "d") && now.Sub(since) >= fullHistoryWindow
}

func parseHistorySince(spec string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return time.Time{}, errors.New("--since cannot be empty")
	}
	if strings.EqualFold(s, historySinceAll) {
		return time.Time{}, nil
	}
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		days, err := strconv.Atoi(s[:len(s)-1])
		if err != nil || days <= 0 {
			return time.Time{}, fmt.Errorf("invalid --since %q: expected a positive number of days (e.g. 90d)", spec)
		}
		if days > maxActiveWindowDays {
			return time.Time{}, fmt.Errorf("invalid --since %q: exceeds maximum of %dd; use all for every session", spec, maxActiveWindowDays)
		}
		return now.Add(-time.Duration(days) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("invalid --since %q: duration must be positive", spec)
		}
		if d > maxActiveWindow {
			return time.Time{}, fmt.Errorf("invalid --since %q: exceeds maximum of %dd; use all for every session", spec, maxActiveWindowDays)
		}
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid --since %q: use all, a duration like 90d or 48h, or a date like 2026-08-01", spec)
}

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

func historyUsageError(cmd *cobra.Command, jsonStream bool, err error) error {
	if !jsonStream && !argsAskForJSONStream(cmd.Flags(), os.Args[1:]) {
		return err
	}
	s := newHistoryStream(cmd.Context(), cmd.OutOrStdout(), nil)
	ret := s.fail(err)
	s.close()
	return s.exitError(ret)
}

func argsAskForJSONStream(flags *pflag.FlagSet, args []string) bool {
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

func confirmSignInLost(dir, profile, authURL, expectUser string, supervised bool) func(context.Context, string) error {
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
			if expectUser != "" {
				return &history.AccountChangedError{Err: accountChanged(expectUser)}
			}
			if supervised {
				return &history.AccountChangedError{Err: accountChanged("")}
			}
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

func historyConsent(configDir, profile string) func(global bool) hookrun.Consent {
	return func(global bool) hookrun.Consent {
		c := hookrun.Consent{Global: global}
		if loaded, err := config.Load(configDir, "", config.Overrides{Profile: profile}); err == nil {
			c.Agents = loaded.Harnesses
		}
		return c
	}
}

func historySources(reg *agents.Registry, chosen map[string]bool) []agents.HistorySource {
	var out []agents.HistorySource
	for _, a := range reg.Supported() {
		if src, ok := a.(agents.HistorySource); ok && harnessSelected(chosen, a) {
			out = append(out, src)
		}
	}
	return out
}

const historyUserAgentPrefix = "terma-history/"

type keepaliveEveryKey struct{}

func historyKeepalive(ctx context.Context, progress func(history.ProgressEvent)) (*history.Keepalive, func(history.ProgressEvent)) {
	if progress == nil {
		return nil, nil
	}
	var mu sync.Mutex
	serial := func(ev history.ProgressEvent) {
		mu.Lock()
		defer mu.Unlock()
		progress(ev)
	}
	every, _ := ctx.Value(keepaliveEveryKey{}).(time.Duration)
	keepalive := history.NewKeepalive(func(ev history.RetryWaitEvent) {
		serial(history.ProgressEvent{Kind: history.ProgressRetryWait, RetryWait: &ev})
	}, every)
	return keepalive, func(ev history.ProgressEvent) {
		keepalive.Mark()
		serial(ev)
	}
}

type retryWaitLine struct {
	Type          string `json:"type"`
	StreamVersion int    `json:"stream_version"`
	Phase         string `json:"phase"`
	Status        int    `json:"status"`
	WaitMS        int64  `json:"wait_ms"`
	ElapsedMS     int64  `json:"elapsed_ms"`
}

func newRetryWaitLine(ev history.RetryWaitEvent) retryWaitLine {
	return retryWaitLine{
		Type:          historyLineRetryWait,
		StreamVersion: historyStreamVersion,
		Phase:         ev.Phase,
		Status:        ev.Status,
		WaitMS:        ev.Wait.Milliseconds(),
		ElapsedMS:     ev.Elapsed.Milliseconds(),
	}
}

func formatRetryWaitTTY(ev history.RetryWaitEvent) string {
	if ev.Status == 0 {
		return fmt.Sprintf("  still waiting on the server (%s, %s so far)...\n", ev.Phase, ev.Elapsed.Round(time.Second))
	}
	return fmt.Sprintf("  server answered HTTP %d; waiting %s before retrying %s (%s so far)...\n",
		ev.Status, ev.Wait.Round(time.Second), ev.Phase, ev.Elapsed.Round(time.Second))
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
