//go:build unix

package config

import (
	"errors"
	"io/fs"
	"syscall"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

func isReadOnlyOS(err error) bool {
	return errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM) || errors.Is(err, fs.ErrPermission)
}

func isReadOnlyDir(dir string) bool { return procinfo.WriteDenied(dir) }

func hasNoWriteBits(info fs.FileInfo) bool { return info.Mode()&0o222 == 0 }
