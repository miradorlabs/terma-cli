//go:build !unix

package tooldiscovery

import (
	"io/fs"
	"os"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

func openNonBlocking(path string) (*os.File, error) {
	return os.Open(path)
}

func dirSearchDenied(string) bool {
	return false
}

func isFileWriteDenied(path string, info fs.FileInfo) bool {
	if procinfo.WriteDenied(path) {
		return true
	}
	return info != nil && info.Mode()&0o200 == 0
}

func isSymlinkLoop(err error) bool {
	return err != nil && strings.Contains(err.Error(), "too many links")
}

func isNotDirErr(error) bool {
	return false
}

func isLinkFileInfo(info fs.FileInfo) bool {
	return isLinkMode(info.Mode())
}

func isLinkMode(m fs.FileMode) bool {
	return m&os.ModeSymlink != 0 || (runtime.GOOS == "windows" && m&os.ModeIrregular != 0)
}
