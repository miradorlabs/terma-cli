package procinfo

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

func IsNixStorePath(p string) bool {
	return IsNixStorePathFor(runtime.GOOS, p)
}

func IsNixStorePathFor(goos, p string) bool {
	if goos == "windows" || p == "" {
		return false
	}
	clean := path.Clean(filepath.ToSlash(p))
	rest, ok := strings.CutPrefix(clean, "/nix/store/")
	return ok && rest != "" && !strings.HasPrefix(rest, "/")
}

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

func resolveBinary(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	if !strings.ContainsAny(p, `/\`) {
		found, err := exec.LookPath(p)
		if err != nil {
			return "", false
		}
		p = found
	}
	if !filepath.IsAbs(p) {
		return "", false
	}
	return p, true
}

func SameBinary(a, b string) bool {
	ra, okA := resolveBinary(a)
	rb, okB := resolveBinary(b)
	return okA && okB && sameFile(ra, rb)
}

func Runnable(p string) bool {
	resolved, ok := resolveBinary(p)
	if !ok {
		return false
	}
	info, err := os.Stat(resolved)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0)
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
