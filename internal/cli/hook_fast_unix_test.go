//go:build unix

package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestFastHookSecondInterruptTerminatesProcess(t *testing.T) {
	bin := termaBinary(t)
	cfgDir := t.TempDir()
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDir, "format"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()

	cmd := exec.Command(bin, "hook", "statusline")
	cmd.Stdin = pr
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + t.TempDir(),
		"TERMA_ENV=dev",
		"TERMA_CONFIG_DIR=" + cfgDir,
		"TERMA_STATE_DIR=" + stateDir,
		"TERMA_NO_UPDATE_CHECK=1",
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	time.Sleep(250 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("first SIGINT: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("fast hook exited on first SIGINT instead of cancelling context: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	_ = cmd.Process.Signal(syscall.SIGINT)

	select {
	case err := <-done:
		exitErr, ok := errors.AsType[*exec.ExitError](err)
		if !ok {
			t.Fatalf("expected ExitError from second SIGINT, got %v", err)
		}
		ws, ok := exitErr.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGINT {
			t.Fatalf("expected SIGINT termination on second interrupt, got err=%v status=%v", err, ws)
		}
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("fast hook ignored second SIGINT while blocked reading stdin")
	}
}
