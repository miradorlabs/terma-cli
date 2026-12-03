//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
)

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

func TestHistoryUploadJSONStreamInterruptExit130(t *testing.T) {
	runStreamSignalInterrupt(t, os.Interrupt, 130)
}

func TestHistoryUploadJSONStreamInterruptExit143(t *testing.T) {
	runStreamSignalInterrupt(t, syscall.SIGTERM, 143)
}

func TestHistoryUploadJSONStreamBlockedStdoutReleasesLock(t *testing.T) {
	bin := termaBinary(t)
	fx := newHistoryFixture(t)
	saveFileBackedSignIn(t, fx)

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
		sent := fx.receivedBy("project-a")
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

	unlock, err := history.LockUpload(fx.stateDir, fx.account, config.DefaultProfile)
	if err != nil {
		t.Fatalf("upload.lock still held after interrupted exit: %v", err)
	}
	unlock()
}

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

func fillPipeFull(t *testing.T, w *os.File) {
	t.Helper()
	rc, err := w.SyscallConn()
	if err != nil {
		t.Fatalf("SyscallConn: %v", err)
	}
	chunks := [][]byte{
		bytes.Repeat([]byte{'x'}, 65536),
		bytes.Repeat([]byte{'x'}, 4096),
		{'x'},
	}
	var fillErr error
	if err := rc.Control(func(fd uintptr) {
		if err := unix.SetNonblock(int(fd), true); err != nil {
			fillErr = err
			return
		}
		defer func() {
			if err := unix.SetNonblock(int(fd), false); err != nil && fillErr == nil {
				fillErr = err
			}
		}()
		for _, buf := range chunks {
			for {
				_, e := unix.Write(int(fd), buf)
				if errors.Is(e, unix.EINTR) {
					continue
				}
				if errors.Is(e, unix.EAGAIN) || errors.Is(e, unix.EWOULDBLOCK) {
					break
				}
				if e != nil {
					fillErr = e
					return
				}
			}
		}
	}); err != nil {
		t.Fatalf("Control: %v", err)
	}
	if fillErr != nil {
		t.Fatalf("fillPipeFull: %v", fillErr)
	}
}

func TestHistoryUploadJSONStreamClosedStdoutFullStderrExits(t *testing.T) {
	bin := termaBinary(t)

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("LookPath(git): %v", err)
	}

	t.Run("closed stdout hits write then SIGINT with full stderr", func(t *testing.T) {
		fx := newHistoryFixture(t)
		saveFileBackedSignIn(t, fx)

		shimDir := t.TempDir()
		inGitMarker := filepath.Join(shimDir, "in_git")
		releaseGitMarker := filepath.Join(shimDir, "release_git")
		shim := fmt.Sprintf("#!/bin/sh\nif [ ! -f %q ]; then\n  : > %q\n  while [ ! -f %q ]; do sleep 0.01; done\nfi\nexec %q \"$@\"\n",
			inGitMarker, inGitMarker, releaseGitMarker, realGit)
		if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o755); err != nil {
			t.Fatalf("write git shim: %v", err)
		}

		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		defer func() { _ = outR.Close() }()
		errR, errW, err := os.Pipe()
		if err != nil {
			_ = outW.Close()
			t.Fatalf("stderr pipe: %v", err)
		}
		defer func() { _ = errR.Close() }()
		fillPipeFull(t, errW)

		cmd := exec.Command(bin, "history", "upload", "--json-stream", "--dry-run")
		cmd.Env = append(os.Environ(),
			"HOME="+t.TempDir(),
			"TERMA_CONFIG_DIR="+fx.cfgDir,
			"TERMA_STATE_DIR="+fx.stateDir,
			"TERMA_NO_UPDATE_CHECK=1",
			"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		)
		cmd.Stdout = outW
		cmd.Stderr = errW
		if err := cmd.Start(); err != nil {
			_ = outW.Close()
			_ = errW.Close()
			t.Fatal(err)
		}
		_ = outW.Close()
		_ = errW.Close()

		waitCh := make(chan error, 1)
		go func() { waitCh <- cmd.Wait() }()

		readStartLine(t, outR, cmd, waitCh, 10*time.Second)

		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(inGitMarker); err == nil {
				break
			}
			select {
			case waitErr := <-waitCh:
				t.Fatalf("child exited before invoking git shim: %v", waitErr)
			case <-time.After(5 * time.Millisecond):
			}
		}
		if _, err := os.Stat(inGitMarker); err != nil {
			_ = cmd.Process.Kill()
			waitErr := <-waitCh
			t.Fatalf("timed out waiting for dry-run discovery to invoke git (waitErr=%v)", waitErr)
		}

		if err := outR.Close(); err != nil {
			t.Fatalf("close stdout read end: %v", err)
		}
		if err := os.WriteFile(releaseGitMarker, []byte("go"), 0o600); err != nil {
			t.Fatalf("release git shim: %v", err)
		}

		select {
		case waitErr := <-waitCh:
			if waitErr == nil {
				t.Fatalf("exit = 0, want non-zero when stdout is closed")
			}
			return
		case <-time.After(300 * time.Millisecond):
			_ = cmd.Process.Signal(os.Interrupt)
		}

		select {
		case waitErr := <-waitCh:
			if waitErr == nil {
				t.Fatalf("exit = 0, want non-zero when stdout is closed")
			}
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-waitCh
			t.Fatal("process hung with closed stdout and full unread stderr after SIGINT")
		}
	})

	t.Run("closed stdout then SIGINT during discovery with full stderr", func(t *testing.T) {
		fx := newHistoryFixture(t)
		saveFileBackedSignIn(t, fx)

		shimDir := t.TempDir()
		inGitMarker := filepath.Join(shimDir, "in_git")
		shim := fmt.Sprintf("#!/bin/sh\nif [ ! -f %q ]; then\n  : > %q\n  exec sleep 10\nfi\nexec %q \"$@\"\n", inGitMarker, inGitMarker, realGit)
		if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o755); err != nil {
			t.Fatalf("write git shim: %v", err)
		}

		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		defer func() { _ = outR.Close() }()
		errR, errW, err := os.Pipe()
		if err != nil {
			_ = outW.Close()
			t.Fatalf("stderr pipe: %v", err)
		}
		defer func() { _ = errR.Close() }()
		fillPipeFull(t, errW)

		cmd := exec.Command(bin, "history", "upload", "--json-stream", "--dry-run")
		cmd.Env = append(os.Environ(),
			"HOME="+t.TempDir(),
			"TERMA_CONFIG_DIR="+fx.cfgDir,
			"TERMA_STATE_DIR="+fx.stateDir,
			"TERMA_NO_UPDATE_CHECK=1",
			"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		)
		cmd.Stdout = outW
		cmd.Stderr = errW
		if err := cmd.Start(); err != nil {
			_ = outW.Close()
			_ = errW.Close()
			t.Fatal(err)
		}
		_ = outW.Close()
		_ = errW.Close()

		waitCh := make(chan error, 1)
		go func() { waitCh <- cmd.Wait() }()

		readStartLine(t, outR, cmd, waitCh, 10*time.Second)

		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(inGitMarker); err == nil {
				break
			}
			select {
			case waitErr := <-waitCh:
				t.Fatalf("child exited before invoking git shim: %v", waitErr)
			case <-time.After(5 * time.Millisecond):
			}
		}
		if _, err := os.Stat(inGitMarker); err != nil {
			_ = cmd.Process.Kill()
			waitErr := <-waitCh
			t.Fatalf("timed out waiting for dry-run discovery to invoke git (waitErr=%v)", waitErr)
		}

		if err := outR.Close(); err != nil {
			t.Fatalf("close stdout read end: %v", err)
		}
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatalf("signal SIGINT: %v", err)
		}

		select {
		case waitErr := <-waitCh:
			if waitErr == nil {
				t.Fatalf("exit = 0, want non-zero when stdout is closed")
			}
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-waitCh
			t.Fatal("process hung with closed stdout and full unread stderr after SIGINT")
		}
	})

	t.Run("lock held with closed stdout and full stderr then SIGINT", func(t *testing.T) {
		fx := newHistoryFixture(t)
		saveFileBackedSignIn(t, fx)

		unlock, err := history.LockUpload(fx.stateDir, fx.account, config.DefaultProfile)
		if err != nil {
			t.Fatalf("LockUpload: %v", err)
		}
		defer unlock()

		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		errR, errW, err := os.Pipe()
		if err != nil {
			_ = outR.Close()
			_ = outW.Close()
			t.Fatalf("stderr pipe: %v", err)
		}
		defer func() { _ = errR.Close() }()
		fillPipeFull(t, errW)
		if err := outR.Close(); err != nil {
			t.Fatalf("close stdout read end: %v", err)
		}

		cmd := exec.Command(bin, "history", "upload", "--json-stream")
		cmd.Env = append(os.Environ(),
			"HOME="+t.TempDir(),
			"TERMA_CONFIG_DIR="+fx.cfgDir,
			"TERMA_STATE_DIR="+fx.stateDir,
			"TERMA_NO_UPDATE_CHECK=1",
		)
		cmd.Stdout = outW
		cmd.Stderr = errW
		if err := cmd.Start(); err != nil {
			_ = outW.Close()
			_ = errW.Close()
			t.Fatal(err)
		}
		_ = outW.Close()
		_ = errW.Close()

		waitCh := make(chan error, 1)
		go func() { waitCh <- cmd.Wait() }()

		select {
		case waitErr := <-waitCh:
			if waitErr == nil {
				t.Fatalf("exit = 0, want non-zero when lock is held and stdout is closed")
			}
			return
		case <-time.After(500 * time.Millisecond):
			_ = cmd.Process.Signal(os.Interrupt)
		}

		select {
		case waitErr := <-waitCh:
			if waitErr == nil {
				t.Fatalf("exit = 0, want non-zero when lock is held and stdout is closed")
			}
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-waitCh
			t.Fatal("process hung with held lock, closed stdout, and full unread stderr after SIGINT")
		}
	})

	t.Run("retired sign-in with draining stdout and full stderr emits error line", func(t *testing.T) {
		fx := newHistoryFixture(t)
		saveFileBackedSignIn(t, fx)
		_ = os.Remove(fx.ccPath)
		_ = os.Remove(fx.cxPath)
		if err := auth.MarkRetired(fx.cfgDir, config.DefaultProfile, ""); err != nil {
			t.Fatalf("MarkRetired: %v", err)
		}

		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		defer func() { _ = outR.Close() }()
		errR, errW, err := os.Pipe()
		if err != nil {
			_ = outW.Close()
			t.Fatalf("stderr pipe: %v", err)
		}
		defer func() { _ = errR.Close() }()
		fillPipeFull(t, errW)

		cmd := exec.Command(bin, "history", "upload", "--json-stream")
		cmd.Env = append(os.Environ(),
			"HOME="+t.TempDir(),
			"TERMA_CONFIG_DIR="+fx.cfgDir,
			"TERMA_STATE_DIR="+fx.stateDir,
			"TERMA_NO_UPDATE_CHECK=1",
		)
		cmd.Stdout = outW
		cmd.Stderr = errW
		if err := cmd.Start(); err != nil {
			_ = outW.Close()
			_ = errW.Close()
			t.Fatal(err)
		}
		_ = outW.Close()
		_ = errW.Close()

		outCh := make(chan string, 1)
		go func() {
			b, _ := io.ReadAll(outR)
			outCh <- string(b)
		}()
		waitCh := make(chan error, 1)
		go func() { waitCh <- cmd.Wait() }()

		var waitErr error
		select {
		case waitErr = <-waitCh:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-waitCh
			t.Fatal("process hung on retired sign-in with draining stdout and full unread stderr")
		}

		var out string
		select {
		case out = <-outCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out draining stdout after process exit")
		}

		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != ExitSignedOut {
			t.Fatalf("exit = %v, want %d\nstdout:\n%s", waitErr, ExitSignedOut, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "error" {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, "error", out)
		}
		if code, _ := lastError(t, out); code != historyErrSignedOut {
			t.Fatalf("error.code = %q, want %q\nstdout:\n%s", code, historyErrSignedOut, out)
		}
	})
}

func readStartLine(t *testing.T, outR *os.File, cmd *exec.Cmd, waitCh <-chan error, timeout time.Duration) {
	t.Helper()
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		l, e := readOneLine(outR)
		ch <- res{l, e}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			_ = cmd.Process.Kill()
			<-waitCh
			t.Fatalf("read start line: %v", r.err)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(r.line), &obj); err != nil || obj["type"] != "start" {
			_ = cmd.Process.Kill()
			<-waitCh
			t.Fatalf("first line = %q, want start event", r.line)
		}
	case waitErr := <-waitCh:
		_ = outR.Close()
		<-ch
		t.Fatalf("child exited before emitting start: %v", waitErr)
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		_ = outR.Close()
		<-waitCh
		<-ch
		t.Fatalf("timed out after %s waiting for start line", timeout)
	}
}
