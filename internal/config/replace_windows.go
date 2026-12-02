//go:build windows

package config

import (
	"errors"
	"os"
	"syscall"
	"time"
)

const errSharingViolation = syscall.Errno(32)

func Rename(from, to string) error { return whileShared(func() error { return os.Rename(from, to) }) }

func Remove(path string) error { return whileShared(func() error { return os.Remove(path) }) }

func whileShared(op func() error) error {
	for wait := time.Millisecond; ; wait *= 2 {
		err := op()
		var errno syscall.Errno
		if err == nil || !errors.As(err, &errno) || errno != syscall.ERROR_ACCESS_DENIED && errno != errSharingViolation || wait > 256*time.Millisecond {
			return err
		}
		time.Sleep(wait)
	}
}
