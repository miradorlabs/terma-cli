package session

import (
	"errors"
	"io/fs"
	"syscall"
)

func folderVanished(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL)
}
