package statusline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const pipeDrain = 100 * time.Millisecond

func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func ReadHead(r io.Reader, limit int) (head []byte, rest io.Reader) {
	if r == nil {
		return nil, nil
	}
	head, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return head, nil
	}
	if len(head) > limit {
		return head, r
	}
	return head, nil
}

func Start(ctx context.Context, command, shell, cwd string, head []byte, rest io.Reader, stdout, stderr io.Writer) (*exec.Cmd, chan error) {
	if shell == "" {
		shell = "sh"
	}
	cmd := exec.CommandContext(ctx, shell, "-c", command)
	cmd.Dir = cwd
	cmd.Env = os.Environ()
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	configureProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "terma: status line renderer did not start: %v\n", err)
		return nil, nil
	}
	go func() {
		defer stdin.Close()
		if _, err := stdin.Write(head); err != nil {
			return
		}
		if rest != nil {
			_, _ = io.Copy(stdin, rest)
		}
	}()
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		if errors.Is(err, exec.ErrWaitDelay) {
			_ = cmd.Cancel()
		}
		done <- err
		close(exited)
	}()

	forwardSignals(cmd, exited)
	return cmd, done
}

func Wait(cmd *exec.Cmd, done chan error) int {
	err := <-done
	if err == nil {
		return 0
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if code := exit.ExitCode(); code >= 0 {
			return code
		}
		return signalExitCode(exit)
	}
	return -1
}
