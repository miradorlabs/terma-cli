//go:build unix

package procinfo

import (
	"os"
	"syscall"
)

func KillGroup(proc *os.Process) error {
	if err := syscall.Kill(-proc.Pid, syscall.SIGKILL); err != nil {
		return proc.Kill()
	}
	return nil
}
