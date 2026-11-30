//go:build unix

package procinfo

import (
	"os/exec"
	"syscall"
)

func Detach(proc *exec.Cmd) {
	proc.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
