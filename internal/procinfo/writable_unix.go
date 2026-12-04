//go:build unix

package procinfo

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func WriteDenied(dir string) bool {
	err := unix.Access(dir, unix.W_OK|unix.X_OK)
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EROFS)
}

func DirWriteDenied(f *os.File) (bool, error) {
	if f == nil {
		return false, os.ErrInvalid
	}
	conn, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	var accessErr error
	if ctrlErr := conn.Control(func(fd uintptr) {
		accessErr = unix.Faccessat(int(fd), ".", unix.W_OK|unix.X_OK, 0)
	}); ctrlErr != nil {
		return false, ctrlErr
	}
	if accessErr == nil {
		return false, nil
	}
	if errors.Is(accessErr, unix.EACCES) || errors.Is(accessErr, unix.EPERM) || errors.Is(accessErr, unix.EROFS) {
		return true, nil
	}
	return false, accessErr
}
