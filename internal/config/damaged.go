package config

import "fmt"

type DamagedFileError struct {
	Path string
	Err  error
}

func (e *DamagedFileError) Error() string {
	return fmt.Sprintf("%s cannot be read, so move it aside, then run `terma setup` (%v)", e.Path, e.Err)
}

func (e *DamagedFileError) Unwrap() error { return e.Err }
