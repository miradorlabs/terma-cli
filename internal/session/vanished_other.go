//go:build !darwin

package session

import (
	"errors"
	"io/fs"
)

func folderVanished(err error) bool { return errors.Is(err, fs.ErrNotExist) }
