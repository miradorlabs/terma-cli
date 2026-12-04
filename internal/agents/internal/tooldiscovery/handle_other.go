//go:build !unix

package tooldiscovery

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
)

var errNotDirectoryOrSymlink = errors.New("not a non-symlink directory")

type dirHandle struct {
	root *os.Root
}

func openVolumeRoot(volRoot string) (*dirHandle, error) {
	r, err := os.OpenRoot(volRoot)
	if err != nil {
		return nil, err
	}
	return &dirHandle{root: r}, nil
}

func (h *dirHandle) close() {
	if h != nil && h.root != nil {
		_ = h.root.Close()
		h.root = nil
	}
}

func (h *dirHandle) clone() (*dirHandle, error) {
	if h == nil || h.root == nil {
		return nil, fs.ErrClosed
	}
	r, err := h.root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	return &dirHandle{root: r}, nil
}

func (h *dirHandle) openChildDirNoFollow(part string) (*dirHandle, error) {
	if h == nil || h.root == nil {
		return nil, fs.ErrClosed
	}
	info, err := h.root.Lstat(part)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errNotDirectoryOrSymlink
	}
	next, err := h.root.OpenRoot(part)
	if err != nil {
		return nil, err
	}
	nextInfo, statErr := next.Stat(".")
	if statErr != nil || !os.SameFile(info, nextInfo) {
		_ = next.Close()
		if statErr != nil {
			return nil, statErr
		}
		return nil, errNotDirectoryOrSymlink
	}
	return &dirHandle{root: next}, nil
}

func (h *dirHandle) lstat(part string) (dirEntryMeta, error) {
	if h == nil || h.root == nil {
		return dirEntryMeta{}, fs.ErrClosed
	}
	info, err := h.root.Lstat(part)
	if err != nil {
		return dirEntryMeta{}, err
	}
	meta := metaFromFileInfo(info)
	if runtime.GOOS == "windows" && !meta.symlink && !meta.dir && info.Mode()&os.ModeIrregular != 0 {
		if _, readErr := h.root.Readlink(part); readErr == nil {
			meta.symlink = true
		}
	}
	return meta, nil
}

func (h *dirHandle) statSelf() (dirEntryMeta, error) {
	if h == nil || h.root == nil {
		return dirEntryMeta{}, fs.ErrClosed
	}
	info, err := h.root.Stat(".")
	if err != nil {
		return dirEntryMeta{}, err
	}
	return metaFromFileInfo(info), nil
}

func (h *dirHandle) readlink(part string) (string, error) {
	if h == nil || h.root == nil {
		return "", fs.ErrClosed
	}
	return h.root.Readlink(part)
}

func (h *dirHandle) openFileNoFollow(part string) (*os.File, error) {
	if h == nil || h.root == nil {
		return nil, fs.ErrClosed
	}
	info, err := h.root.Lstat(part)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fs.ErrInvalid
	}
	f, err := h.root.Open(part)
	if err != nil {
		return nil, err
	}
	st, statErr := f.Stat()
	if statErr != nil || !st.Mode().IsRegular() || !os.SameFile(info, st) {
		_ = f.Close()
		if statErr != nil {
			return nil, statErr
		}
		return nil, fs.ErrInvalid
	}
	return f, nil
}

func (h *dirHandle) readDir() ([]os.DirEntry, error) {
	if h == nil || h.root == nil {
		return nil, fs.ErrClosed
	}
	f, err := h.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.ReadDir(-1)
}

func (h *dirHandle) openForWriteCheck() (*os.File, error) {
	if h == nil || h.root == nil {
		return nil, fs.ErrClosed
	}
	return h.root.Open(".")
}

func isSymlinkOrNotDirErr(err error) bool {
	return errors.Is(err, errNotDirectoryOrSymlink)
}

func metaFromFileInfo(info fs.FileInfo) dirEntryMeta {
	m := info.Mode()
	noBits := false
	if runtime.GOOS != "windows" {
		noBits = m&0o222 == 0 || m&0o111 == 0
	}
	return dirEntryMeta{
		dir:                 info.IsDir(),
		symlink:             m&os.ModeSymlink != 0,
		regular:             m.IsRegular(),
		noWriteOrSearchBits: noBits,
	}
}
