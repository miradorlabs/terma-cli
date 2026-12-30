package agentstest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func RunWithCommand(m *testing.M, name, version string) int {
	dir, err := os.MkdirTemp("", "terma-test-path")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	script := "#!/bin/sh\necho '" + version + "'\n"
	if runtime.GOOS == "windows" {
		name, script = name+".bat", "@echo "+version+"\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}
