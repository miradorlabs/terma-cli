//go:build !unix

package config

import (
	"errors"
	"io/fs"
)

func isReadOnlyOS(err error) bool { return errors.Is(err, fs.ErrPermission) }

func isReadOnlyDir(string) bool { return false }

func hasNoWriteBits(info fs.FileInfo) bool { return info.Mode()&0o200 == 0 }
