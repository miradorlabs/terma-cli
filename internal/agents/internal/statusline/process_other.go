//go:build !unix

package statusline

import "os/exec"

func configureProcess(cmd *exec.Cmd) {
	cmd.WaitDelay = pipeDrain
}

func forwardSignals(*exec.Cmd, <-chan struct{}) {}

func signalExitCode(*exec.ExitError) int { return -1 }
