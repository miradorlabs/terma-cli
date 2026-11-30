//go:build !unix && !windows

package procinfo

import "os/exec"

func Detach(*exec.Cmd) {}
