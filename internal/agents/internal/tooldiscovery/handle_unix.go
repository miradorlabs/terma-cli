//go:build unix

package tooldiscovery

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

type dirHandle struct {
	fd int
}

func openVolumeRoot(volRoot string) (*dirHandle, error) {
	fd, err := unix.Open(volRoot, dirOpenAccessFlag|unix.O_DIRECTORY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return &dirHandle{fd: fd}, nil
}

func (h *dirHandle) close() {
	if h != nil && h.fd >= 0 {
		_ = unix.Close(h.fd)
		h.fd = -1
	}
}

func (h *dirHandle) clone() (*dirHandle, error) {
	if h == nil || h.fd < 0 {
		return nil, fs.ErrClosed
	}
	dupFD, err := unix.FcntlInt(uintptr(h.fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return &dirHandle{fd: dupFD}, nil
}

func (h *dirHandle) openChildDirNoFollow(part string) (*dirHandle, error) {
	if h == nil || h.fd < 0 {
		return nil, fs.ErrClosed
	}
	fd, err := unix.Openat(h.fd, part, dirOpenAccessFlag|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return &dirHandle{fd: fd}, nil
}

func (h *dirHandle) lstat(part string) (dirEntryMeta, error) {
	if h == nil || h.fd < 0 {
		return dirEntryMeta{}, fs.ErrClosed
	}
	var st unix.Stat_t
	if err := unix.Fstatat(h.fd, part, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return dirEntryMeta{}, err
	}
	return metaFromUnixStat(st), nil
}

func (h *dirHandle) statSelf() (dirEntryMeta, error) {
	if h == nil || h.fd < 0 {
		return dirEntryMeta{}, fs.ErrClosed
	}
	var st unix.Stat_t
	if err := unix.Fstat(h.fd, &st); err != nil {
		return dirEntryMeta{}, err
	}
	return metaFromUnixStat(st), nil
}

func (h *dirHandle) readlink(part string) (string, error) {
	if h == nil || h.fd < 0 {
		return "", fs.ErrClosed
	}
	for size := 256; size <= 65536; size *= 2 {
		buf := make([]byte, size)
		n, err := unix.Readlinkat(h.fd, part, buf)
		if err != nil {
			return "", err
		}
		if n < size {
			return string(buf[:n]), nil
		}
	}
	return "", unix.ENAMETOOLONG
}

func (h *dirHandle) openFileNoFollow(part string) (*os.File, error) {
	if h == nil || h.fd < 0 {
		return nil, fs.ErrClosed
	}
	fd, err := unix.Openat(h.fd, part, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), part), nil
}

func (h *dirHandle) readDir() ([]os.DirEntry, error) {
	if h == nil || h.fd < 0 {
		return nil, fs.ErrClosed
	}
	fd, err := unix.Openat(h.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), ".")
	defer func() { _ = f.Close() }()
	return f.ReadDir(-1)
}

func (h *dirHandle) openForWriteCheck() (*os.File, error) {
	if h == nil || h.fd < 0 {
		return nil, fs.ErrClosed
	}
	dupFD, err := unix.FcntlInt(uintptr(h.fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(dupFD), "."), nil
}

func isSymlinkOrNotDirErr(err error) bool {
	return errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR)
}

func metaFromUnixStat(st unix.Stat_t) dirEntryMeta {
	typ := st.Mode & unix.S_IFMT
	return dirEntryMeta{
		dir:                 typ == unix.S_IFDIR,
		symlink:             typ == unix.S_IFLNK,
		regular:             typ == unix.S_IFREG,
		noWriteOrSearchBits: st.Mode&0o222 == 0 || st.Mode&0o111 == 0,
	}
}
