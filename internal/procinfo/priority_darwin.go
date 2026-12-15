//go:build darwin

package procinfo

import "golang.org/x/sys/unix"

func SetLowPriority() error {
	if err := unix.Setpriority(unix.PRIO_DARWIN_PROCESS, 0, unix.PRIO_DARWIN_BG); err == nil {
		return nil
	}
	return unix.Setpriority(unix.PRIO_PROCESS, 0, 10)
}
