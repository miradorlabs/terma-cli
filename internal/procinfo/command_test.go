//go:build darwin || linux

package procinfo

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCommandOfReadsAnotherProcessWithoutRunningPS(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	cmd := exec.Command(sleep, "61")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	t.Setenv("PATH", "")
	ppid, command := CommandOf(cmd.Process.Pid)
	if ppid != os.Getpid() || command != sleep+" 61" {
		t.Errorf("got parent %d and command %q, want %d and %q", ppid, command, os.Getpid(), sleep+" 61")
	}
}

func TestCommandOfNoProcess(t *testing.T) {
	for _, pid := range []int{0, -1, 1 << 30} {
		if ppid, command := CommandOf(pid); ppid != 0 || strings.TrimSpace(command) != "" {
			t.Errorf("pid %d: got %d %q", pid, ppid, command)
		}
	}
}
