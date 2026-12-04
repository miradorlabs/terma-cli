//go:build !unix

package tooldiscovery

import (
	"io/fs"
	"os"
	"runtime"
	"strings"
)

func openNonBlocking(path string) (*os.File, error) {
	return os.Open(path)
}

func dirSearchDenied(string) bool {
	return false
}

func isSymlinkLoop(err error) bool {
	return err != nil && strings.Contains(err.Error(), "too many links")
}

func isNotDirErr(error) bool {
	return false
}

func isLinkFileInfo(info fs.FileInfo) bool {
	m := info.Mode()
	return m&os.ModeSymlink != 0 || (runtime.GOOS == "windows" && m&os.ModeIrregular != 0)
}
