package procinfo

import (
	"time"

	"golang.org/x/sys/unix"
)

func Running(path string) []Process {
	var out []Process
	for _, pid := range allPIDs() {
		exe, found := executableOf(pid)
		if !found || exe.Path != path {
			continue
		}
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil || kp == nil {
			continue
		}
		out = append(out, Process{PID: pid, Started: time.Unix(kp.Proc.P_starttime.Unix()), Env: environOf(pid)})
	}
	return out
}

func environOf(pid int) []string {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil
	}
	return parseProcArgs2(raw)
}
