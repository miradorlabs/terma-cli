package cli

import (
	"errors"
	"strconv"
)

const (
	ExitBackoff         = 2
	ExitIncomplete      = 3
	ExitUploadRunning   = 4
	ExitNotSetUp        = 5
	ExitSignedOut       = 6
	ExitAccountMismatch = 7
	ExitRestart         = 75
	ExitYielded         = 76
	ExitRetryDeferred   = 77
)

type exitError struct{ code int }

func (e exitError) Error() string { return "exit code " + strconv.Itoa(e.code) }

func exitWith(code int) error { return exitError{code: code} }

func exitCodeOf(err error) (int, bool) {
	if e, ok := errors.AsType[exitError](err); ok {
		return e.code, true
	}
	return 0, false
}
