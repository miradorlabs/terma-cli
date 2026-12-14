package history

import "golang.org/x/sys/unix"

type inotifyWatch int

func newTreeWatch() treeWatch {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil
	}
	return inotifyWatch(fd)
}

func (w inotifyWatch) add(path string) error {
	_, err := unix.InotifyAddWatch(int(w), path, unix.IN_DONT_FOLLOW|unix.IN_MODIFY|unix.IN_CLOSE_WRITE|unix.IN_ATTRIB|unix.IN_CREATE|unix.IN_DELETE|unix.IN_DELETE_SELF|unix.IN_MOVE|unix.IN_MOVE_SELF)
	return err
}
func (w inotifyWatch) clean() bool {
	var buf [4096]byte
	_, err := unix.Read(int(w), buf[:])
	return err == unix.EAGAIN
}
func (w inotifyWatch) close() { _ = unix.Close(int(w)) }
