package history

import (
	"io/fs"

	"golang.org/x/sys/unix"
)

type vnodeWatch struct {
	queue int
	files []int
	limit int
}

func newTreeWatch() treeWatch {
	var lim unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_NOFILE, &lim) != nil {
		return nil
	}
	fd, err := unix.Kqueue()
	if err != nil {
		return nil
	}
	unix.CloseOnExec(fd)
	return &vnodeWatch{queue: fd, limit: int(min(lim.Cur/8, 8192))}
}
func (w *vnodeWatch) add(path string, d fs.DirEntry) error {
	if d.IsDir() {
		var st unix.Statfs_t
		if unix.Statfs(path, &st) != nil || st.Flags&unix.MNT_LOCAL == 0 {
			return fs.ErrInvalid
		}
	}
	if len(w.files) >= w.limit {
		return unix.EMFILE
	}
	fd, err := unix.Open(path, unix.O_EVTONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	w.files = append(w.files, fd)
	ev := unix.Kevent_t{Ident: uint64(fd), Filter: unix.EVFILT_VNODE, Flags: unix.EV_ADD | unix.EV_CLEAR, Fflags: unix.NOTE_WRITE | unix.NOTE_EXTEND | unix.NOTE_ATTRIB | unix.NOTE_LINK | unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_REVOKE}
	_, err = unix.Kevent(w.queue, []unix.Kevent_t{ev}, nil, nil)
	return err
}
func (w *vnodeWatch) clean() bool {
	var events [1]unix.Kevent_t
	n, err := unix.Kevent(w.queue, nil, events[:], &unix.Timespec{})
	return err == nil && n == 0
}
func (w *vnodeWatch) close() {
	_ = unix.Close(w.queue)
	for _, fd := range w.files {
		_ = unix.Close(fd)
	}
}
