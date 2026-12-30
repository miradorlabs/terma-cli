package cli

import (
	"errors"
	"strconv"
)

// exitError carries a code without error text: the command has already explained itself.
type exitError struct{ code int }

func (e exitError) Error() string { return "exit code " + strconv.Itoa(e.code) }

func exitWith(code int) error { return exitError{code: code} }

func exitCodeOf(err error) (int, bool) {
	if e, ok := errors.AsType[exitError](err); ok {
		return e.code, true
	}
	return 0, false
}
