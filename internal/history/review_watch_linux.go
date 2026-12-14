package history

import (
	"io/fs"
	"syscall"

	"golang.org/x/sys/unix"
)

type inotifyWatch int

func newTreeWatch() treeWatch {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil
	}
	return inotifyWatch(fd)
}

func (w inotifyWatch) add(path string, d fs.DirEntry) error {
	if !d.IsDir() {
		info, err := d.Info()
		if err != nil {
			return err
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink == 1 {
			return nil
		}
	} else {
		var st unix.Statfs_t
		if err := unix.Statfs(path, &st); err != nil {
			return err
		}
		switch uint32(st.Type) {
		case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.TMPFS_MAGIC, unix.OVERLAYFS_SUPER_MAGIC, unix.F2FS_SUPER_MAGIC:
		default:
			return fs.ErrInvalid
		}
	}
	_, err := unix.InotifyAddWatch(int(w), path, unix.IN_DONT_FOLLOW|unix.IN_MODIFY|unix.IN_CLOSE_WRITE|unix.IN_ATTRIB|unix.IN_CREATE|unix.IN_DELETE|unix.IN_DELETE_SELF|unix.IN_MOVE|unix.IN_MOVE_SELF)
	return err
}
func (w inotifyWatch) clean() bool {
	var buf [4096]byte
	_, err := unix.Read(int(w), buf[:])
	return err == unix.EAGAIN
}
func (w inotifyWatch) close() { _ = unix.Close(int(w)) }
