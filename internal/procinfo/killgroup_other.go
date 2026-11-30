//go:build !unix

package procinfo

import "os"

func KillGroup(proc *os.Process) error { return proc.Kill() }
