//go:build darwin || linux

package procinfo

import (
	"bufio"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCommandOfReadsAnotherProcessWithoutRunningPS(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "echo ready; read line")
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("waiting for child: %q, %v", line, err)
	}
	t.Setenv("PATH", "")
	ppid, command := CommandOf(cmd.Process.Pid)
	if want := strings.Join(cmd.Args, " "); ppid != os.Getpid() || command != want {
		t.Errorf("got parent %d and command %q, want %d and %q", ppid, command, os.Getpid(), want)
	}
}

func TestCommandOfNoProcess(t *testing.T) {
	for _, pid := range []int{0, -1, 1 << 30} {
		if ppid, command := CommandOf(pid); ppid != 0 || strings.TrimSpace(command) != "" {
			t.Errorf("pid %d: got %d %q", pid, ppid, command)
		}
	}
}
