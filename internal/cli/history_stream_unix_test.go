//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
)

// readOneLine reads bytes from f until '\n' without buffering ahead, so unread bytes remain
// in the OS pipe for pipe-full tests.
func readOneLine(f *os.File) (string, error) {
	var buf bytes.Buffer
	var b [1]byte
	for {
		n, err := f.Read(b[:])
		if n > 0 {
			buf.WriteByte(b[0])
			if b[0] == '\n' {
				return buf.String(), nil
			}
		}
		if err != nil {
			return buf.String(), err
		}
	}
}

// pipeWritable reports whether the write end of an OS pipe currently has buffer space
// (POLLOUT set), without writing any bytes or changing non-blocking state.
func pipeWritable(f *os.File) (bool, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	var writable bool
	var pollErr error
	if err := rc.Control(func(fd uintptr) {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
		n, e := unix.Poll(fds, 0)
		for errors.Is(e, unix.EINTR) {
			n, e = unix.Poll(fds, 0)
		}
		pollErr = e
		writable = n > 0 && fds[0].Revents&unix.POLLOUT != 0
	}); err != nil {
		return false, err
	}
	return writable, pollErr
}

// pipeUnreadBytes returns the number of unread bytes currently buffered in the OS pipe
// read end via FIONREAD.
func pipeUnreadBytes(f *os.File) (int, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	var n int
	var ioctlErr error
	if err := rc.Control(func(fd uintptr) {
		n, ioctlErr = unix.IoctlGetInt(int(fd), fionreadIoctl)
	}); err != nil {
		return 0, err
	}
	return n, ioctlErr
}

// saveFileBackedSignIn writes the fixture's sign-in into user-credentials.json so a child
// terma binary reads it without touching the host system keychain.
func saveFileBackedSignIn(t *testing.T, fx *historyFixture) {
	t.Helper()
	if err := config.UpdateFile(fx.cfgDir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	cred := storedSession(&fakeAuth{srv: fx.srv})
	if err := saveSignIn(fx.cfgDir, cred); err != nil {
		t.Fatal(err)
	}
}

// runStreamSignalInterrupt runs `terma history upload --json-stream` in a subprocess, waits
// until /v1/logs is in flight, sends sig, and waits until the child's HTTP request context
// cancels before the server handler returns, verifying exit code and literal "interrupted":true.
func runStreamSignalInterrupt(t *testing.T, sig os.Signal, wantCode int) {
	t.Helper()
	bin := termaBinary(t)
	fx := newHistoryFixture(t)
	saveFileBackedSignIn(t, fx)

	hitLogs := make(chan struct{}, 1)
	fx.answer(func(f *historyFixture) {
		f.onLogsCtx = func(reqCtx context.Context, _ string) {
			select {
			case hitLogs <- struct{}{}:
			default:
			}
			// Wait deterministically for the child to cancel the in-flight HTTP request in
			// response to the signal rather than racing a 200 response ahead of signal handling.
			select {
			case <-reqCtx.Done():
			case <-time.After(15 * time.Second):
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "history", "upload", "--json-stream")
	cmd.Env = append(os.Environ(),
		"TERMA_CONFIG_DIR="+fx.cfgDir,
		"TERMA_STATE_DIR="+fx.stateDir,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-hitLogs:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("timed out waiting for upload to reach /v1/logs\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}

	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatalf("signal %v: %v", sig, err)
	}

	waitErr := cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != wantCode {
		t.Fatalf("exit = %v, want exit code %d\nstdout:\n%s\nstderr:\n%s", waitErr, wantCode, stdout.String(), stderr.String())
	}

	lines := streamLines(t, stdout.String())
	if last := lines[len(lines)-1]; last["type"] != "summary" {
		t.Fatalf("last line = %v, want summary (types=%s)", last, streamTypes(lines))
	}
	assertSummaryInterrupted(t, stdout.String(), true)
}

// Interrupting a --json-stream upload with SIGINT ends with a summary whose wire key
// "interrupted" is true (and no error line) and process exit code 130.
func TestHistoryUploadJSONStreamInterruptExit130(t *testing.T) {
	runStreamSignalInterrupt(t, os.Interrupt, 130)
}

// Interrupting a --json-stream upload with SIGTERM ends with a summary whose wire key
// "interrupted" is true (and no error line) and process exit code 143.
func TestHistoryUploadJSONStreamInterruptExit143(t *testing.T) {
	runStreamSignalInterrupt(t, syscall.SIGTERM, 143)
}

// A reader that stops draining stdout must not keep upload.lock held after an interrupt:
// once the OS pipe is provably full at capacity and the child is blocked in write(1),
// sending SIGINT makes the child give up after cancelGracePeriod, release the lock, and exit 130.
func TestHistoryUploadJSONStreamBlockedStdoutReleasesLock(t *testing.T) {
	bin := termaBinary(t)
	fx := newHistoryFixture(t)
	saveFileBackedSignIn(t, fx)

	// 600 sessions emit ~240 KiB of stream lines, far exceeding both macOS's expanded
	// 64 KiB pipe (BIG_PIPE_SIZE) and Linux's 64 KiB pipe buffer.
	const totalSessions = 600
	oldTime := time.Now().UTC().Add(-4 * time.Hour)
	projectDir := filepath.Dir(fx.ccPath)
	for i := range totalSessions {
		sid := fmt.Sprintf("33333333-3333-3333-3333-%012d", i)
		p := filepath.Join(projectDir, sid+".jsonl")
		content := strings.Join([]string{
			`{"type":"user","uuid":"u1","promptId":"p1","sessionId":"` + sid + `","cwd":` + jsonQuote(fx.repoA) + `,"version":"2.1.301","timestamp":"` + oldTime.Format(time.RFC3339Nano) + `","message":{"role":"user","content":"blocked pipe test prompt"}}`,
			`{"type":"assistant","uuid":"a1","sessionId":"` + sid + `","cwd":` + jsonQuote(fx.repoA) + `,"version":"2.1.301","timestamp":"` + oldTime.Add(time.Second).Format(time.RFC3339Nano) + `","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"blocked pipe test reply"}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, oldTime, oldTime)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "history", "upload", "--json-stream")
	cmd.Env = append(os.Environ(),
		"TERMA_CONFIG_DIR="+fx.cfgDir,
		"TERMA_STATE_DIR="+fx.stateDir,
	)
	cmd.Stdout = pw
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	// Wait for the child's "start" line (emitted only after upload.lock is acquired), without
	// ever touching upload.lock from the parent.
	type lineRes struct {
		line string
		err  error
	}
	startCh := make(chan lineRes, 1)
	go func() {
		l, err := readOneLine(pr)
		startCh <- lineRes{line: l, err: err}
	}()
	select {
	case r := <-startCh:
		if r.err != nil {
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("read start line: %v (stderr=%q)", r.err, stderr.String())
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(r.line), &obj); err != nil || obj["type"] != "start" {
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("first line = %q (%v), want start", r.line, err)
		}
	case err := <-done:
		t.Fatalf("child exited before emitting start: %v (stderr=%q)", err, stderr.String())
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("timed out waiting for start line (stderr=%q)", stderr.String())
	}

	// Stop reading pr and wait until the pipe stops accepting writes (POLLOUT clear) with
	// unread bytes present AND both unread bytes and uploaded session count stay flat for
	// 150ms, proving the child is blocked in write(1) regardless of OS pipe buffer size.
	fillDeadline := time.NewTimer(30 * time.Second)
	defer fillDeadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	lastUnread, lastSent, stableTicks := -1, -1, 0
	for {
		unread, ioctlErr := pipeUnreadBytes(pr)
		if ioctlErr != nil {
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("FIONREAD pipe: %v", ioctlErr)
		}
		writable, pollErr := pipeWritable(pw)
		if pollErr != nil {
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("poll pipe: %v", pollErr)
		}
		sent := fx.receivedBy("team-a")
		if unread > 0 && !writable && unread == lastUnread && sent == lastSent {
			stableTicks++
			if stableTicks >= 15 {
				break
			}
		} else {
			lastUnread, lastSent, stableTicks = unread, sent, 0
		}
		select {
		case err := <-done:
			t.Fatalf("child exited before blocking on full stdout pipe: %v (unread=%d sent=%d stderr=%q)", err, unread, sent, stderr.String())
		case <-fillDeadline.C:
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("timed out waiting for child to block on full stdout pipe (unread=%d writable=%v sent=%d stderr=%q)", unread, writable, sent, stderr.String())
		case <-ticker.C:
		}
	}
	if lastSent >= totalSessions {
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("child already uploaded %d/%d sessions before pipe blocked", lastSent, totalSessions)
	}
	// Close parent's write end before signalling so only the child owns it.
	_ = pw.Close()

	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal interrupt: %v", err)
	}

	select {
	case waitErr := <-done:
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 130 {
			t.Fatalf("exit = %v, want 130; stderr=%q", waitErr, stderr.String())
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("process hung on full unread stdout pipe after SIGINT (unread=%d sent=%d); stderr=%q", lastUnread, lastSent, stderr.String())
	}

	// Lock must be released immediately after exit.
	unlock, err := history.LockUpload(fx.stateDir, fx.account, config.DefaultProfile)
	if err != nil {
		t.Fatalf("upload.lock still held after interrupted exit: %v", err)
	}
	unlock()
}

// R2: When HOME and config/state directory variables are unset, `terma` fails before any
// command runs (matching main): empty stdout, the directory error on stderr, exit 1.
func TestHistoryUploadJSONStreamHomeUnsetSubprocess(t *testing.T) {
	bin := termaBinary(t)
	var cleanEnv []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "TERMA_CONFIG_DIR", "TERMA_STATE_DIR":
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "json-stream", args: []string{"history", "upload", "--json-stream"}},
		{name: "text", args: []string{"history", "upload"}},
		{name: "version", args: []string{"--version"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, tc.args...)
			cmd.Env = cleanEnv
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
				t.Fatalf("exit = %v, want 1\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			if !strings.Contains(stderr.String(), "Error:") || !strings.Contains(stderr.String(), "directory") {
				t.Errorf("stderr = %q, want Error: ... directory ...", stderr.String())
			}
		})
	}
}

// Closing stdout after SIGINT or SIGTERM must not kill a --json-stream process with SIGPIPE
// (status 141): the write returns EPIPE and exitError preserves 130 (SIGINT) or 143 (SIGTERM).
func TestHistoryUploadJSONStreamClosedStdoutAfterSignal(t *testing.T) {
	cases := []struct {
		name     string
		sig      os.Signal
		wantCode int
	}{
		{name: "SIGINT exits 130", sig: os.Interrupt, wantCode: 130},
		{name: "SIGTERM exits 143", sig: syscall.SIGTERM, wantCode: 143},
		{name: "no signal exits 1", sig: nil, wantCode: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := termaBinary(t)
			fx := newHistoryFixture(t)
			saveFileBackedSignIn(t, fx)

			inLogs := make(chan struct{}, 1)
			releaseLogs := make(chan struct{})
			fx.answer(func(f *historyFixture) {
				f.onLogsCtx = func(reqCtx context.Context, _ string) {
					select {
					case inLogs <- struct{}{}:
					default:
					}
					select {
					case <-reqCtx.Done():
					case <-releaseLogs:
					case <-time.After(15 * time.Second):
					}
				}
			})

			pr, pw, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe: %v", err)
			}
			defer func() { _ = pr.Close() }()

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "history", "upload", "--json-stream")
			cmd.Env = append(os.Environ(),
				"TERMA_CONFIG_DIR="+fx.cfgDir,
				"TERMA_STATE_DIR="+fx.stateDir,
			)
			cmd.Stdout = pw
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				_ = pw.Close()
				t.Fatal(err)
			}
			_ = pw.Close()

			// Drain stream lines until session_start and wait until /v1/logs is in flight,
			// then close the pipe read end before signalling (or releasing) so the next write hits EPIPE.
			readDone := make(chan struct{})
			go func() {
				defer close(readDone)
				for {
					line, rerr := readOneLine(pr)
					if rerr != nil {
						return
					}
					var obj map[string]any
					if json.Unmarshal([]byte(line), &obj) == nil && obj["type"] == "session_start" {
						return
					}
				}
			}()

			select {
			case <-inLogs:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("timed out waiting for /v1/logs; stderr=%q", stderr.String())
			}
			select {
			case <-readDone:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("timed out reading session_start; stderr=%q", stderr.String())
			}

			if err := pr.Close(); err != nil {
				t.Fatalf("close stdout pipe: %v", err)
			}
			if tc.sig != nil {
				if err := cmd.Process.Signal(tc.sig); err != nil {
					t.Fatalf("signal %v: %v", tc.sig, err)
				}
			} else {
				close(releaseLogs)
			}

			waitErr := cmd.Wait()
			var exitErr *exec.ExitError
			if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != tc.wantCode {
				code := -1
				if exitErr != nil {
					code = exitErr.ExitCode()
				}
				t.Fatalf("exit = %v (code=%d), want %d (must not die from SIGPIPE/141); stderr=%q", waitErr, code, tc.wantCode, stderr.String())
			}
		})
	}
}
