//go:build !windows

package e2e

import (
	"os"
	"syscall"
)

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func stopRelay(_ string, pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

func killProcess(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }

func ownGroup() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

func interruptGroup(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGINT) }

func killGroup(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGKILL) }

func lockHeld(f *os.File) bool {
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}
