//go:build linux

package procinfo

import (
	"errors"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

const (
	ioprioWhoProcess = 1
	ioprioIdleBest   = 2<<13 | 7
)

func SetLowPriority() error {
	tids := []int{0}
	if entries, err := os.ReadDir("/proc/self/task"); err == nil {
		tids = tids[:0]
		for _, e := range entries {
			if tid, err := strconv.Atoi(e.Name()); err == nil {
				tids = append(tids, tid)
			}
		}
	}
	var errs []error
	for _, tid := range tids {
		if err := unix.Setpriority(unix.PRIO_PROCESS, tid, 10); err != nil {
			errs = append(errs, err)
		}
		_, _, _ = unix.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(tid), ioprioIdleBest)
	}
	return errors.Join(errs...)
}
