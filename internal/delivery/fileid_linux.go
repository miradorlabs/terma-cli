//go:build linux

package delivery

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func fileIdentity(path string) string {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_INO|unix.STATX_BTIME, &st); err != nil {
		var fallback unix.Stat_t
		if unix.Stat(path, &fallback) != nil {
			return ""
		}
		return fmt.Sprintf("%x-%x", fallback.Dev, fallback.Ino)
	}
	id := fmt.Sprintf("%x-%x", unix.Mkdev(st.Dev_major, st.Dev_minor), st.Ino)
	if st.Mask&unix.STATX_BTIME != 0 {
		id += fmt.Sprintf("-%x-%x", st.Btime.Sec, st.Btime.Nsec)
	}
	return id
}
