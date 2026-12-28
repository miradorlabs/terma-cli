//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"syscall"
)

var systemPath = []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}

func hostEnv(string) []string { return nil }

func exeName(name string) string { return name }

func npmShim(name string) string { return name }

func linkBinary(target, dir, name string) error {
	link := filepath.Join(dir, name)
	if _, err := os.Lstat(link); err == nil {
		return nil
	}
	return os.Symlink(target, link)
}

func runAsTermaShim() {}

func replaceExecutable(path string, data []byte) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(path+".tmp", data, 0o755); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (sb *Sandbox) writeShim() {
	shim := "#!/bin/sh\n" +
		"# Records a hook's stdin, then runs terma with it. Written by the live suite.\n" +
		"if [ \"$1\" = hook ]; then\n" +
		"  e=\"$2\"; [ \"$e\" = --user ] && e=\"$3\"\n" +
		"  f=\"" + sb.payloadDir() + "/$(date +%s%N)-$e.json\"\n" +
		"  cat > \"$f\"\n" +
		"  exec \"" + sb.Terma + "\" \"$@\" < \"$f\"\n" +
		"fi\n" +
		"exec \"" + sb.Terma + "\" \"$@\"\n"
	path := filepath.Join(sb.Dir, "path", "terma")
	_ = os.WriteFile(path+".tmp", []byte(shim), 0o755)
	_ = os.Rename(path+".tmp", path)
}

func envDump(path string) string { return "env > " + path }

func printJoined(head, tail string) string { return "printf " + head + "%s " + tail }

func printWord(word string) string { return "printf " + word }
