package procinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func AbsExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if started := startedAs(); started != "" && sameFile(started, exe) {
		return started, nil
	}
	return filepath.Abs(exe)
}

func startedAs() string {
	arg := os.Args[0]
	if !strings.ContainsAny(arg, `/\`) {
		var err error
		if arg, err = exec.LookPath(arg); err != nil {
			return ""
		}
	}
	abs, err := filepath.Abs(arg)
	if err != nil {
		return ""
	}
	return abs
}

func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

type Executable struct {
	Path string
	Run  string
}

func ExecutableOf(pid int) (Executable, bool) {
	if pid <= 0 {
		return Executable{}, false
	}
	return executableOf(pid)
}
