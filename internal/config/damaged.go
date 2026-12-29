package config

import (
	"errors"
	"fmt"
	"io/fs"
)

type DamagedFileError struct {
	Path string
	Err  error
}

func (e *DamagedFileError) Error() string {
	advice := fmt.Sprintf("%s cannot be read, so move it aside, then run `terma setup`", e.Path)
	if cause, ok := errors.AsType[*fs.PathError](e.Err); ok {
		return fmt.Sprintf("%s (%v)", advice, cause.Err)
	}
	return advice
}

func (e *DamagedFileError) Unwrap() error { return e.Err }
