//go:build unix

package tooldiscovery

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func openNonBlocking(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func dirSearchDenied(dir string) bool {
	err := unix.Access(dir, unix.X_OK)
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EROFS)
}

func isSymlinkLoop(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, unix.ELOOP) || strings.Contains(err.Error(), "too many links")
}

func isNotDirErr(err error) bool {
	return errors.Is(err, unix.ENOTDIR)
}

func isLinkFileInfo(info fs.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}
