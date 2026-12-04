//go:build unix

package procinfo

import (
	"errors"

	"golang.org/x/sys/unix"
)

func WriteDenied(dir string) bool {
	err := unix.Access(dir, unix.W_OK|unix.X_OK)
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EROFS)
}
