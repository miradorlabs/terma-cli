package procinfo

import (
	"bytes"
	"encoding/binary"
	"time"

	"golang.org/x/sys/unix"
)

type Process struct {
	PID     int
	Started time.Time
	Env     []string
}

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
	if err != nil || len(raw) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(raw))
	fields := bytes.Split(raw[4:], []byte{0})
	i := 1
	for i < len(fields) && len(fields[i]) == 0 {
		i++
	}
	i += argc
	var env []string
	for ; i < len(fields) && len(fields[i]) > 0; i++ {
		env = append(env, string(fields[i]))
	}
	return env
}
