package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

const UpgradeTimeout = 15 * time.Minute

const probeTimeout = time.Minute

var ErrNotOffered = errors.New("its package manager does not offer it yet; terma asks again later")

var ErrBusy = errors.New("another of its package manager's processes is running; terma asks again later")

var errLeftRunning = errors.New("left to finish by itself")

func logNote(path string) string {
	return "its output is in " + path + " (" + filepath.Base(path) + ".1 once terma tries again)"
}

type UpgradeRequest struct {
	From, To    string
	Log         string
	RefreshTaps bool
}

func (m Manager) Upgrade(ctx context.Context, r UpgradeRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if m.Name != "Homebrew" || len(m.Argv) == 0 {
		return "", fmt.Errorf("terma cannot run %s for this installation; run `%s`", m.Name, m.Command)
	}
	env, argv := m.backgroundEnv(os.Environ(), r.RefreshTaps), m.Argv
	log := openLog(r.Log)
	if log != nil {
		defer func() { _ = log.Close() }()
		fmt.Fprintf(log, "%s terma: upgrading %s → %s with %s: %s\n", time.Now().UTC().Format(time.RFC3339), r.From, r.To, m.Name, strings.Join(argv, " "))
	}
	ran := RunDetached(ctx, logWriter(log), env, argv...)
	got, err := InstalledVersion(context.WithoutCancel(ctx), m.Terma)
	switch {
	case err == nil && Newer(r.From, got):
		return got, nil
	case errors.Is(ctx.Err(), context.Canceled) && errors.Is(ran, errLeftRunning):
		return "", ran
	case errors.Is(ctx.Err(), context.Canceled):
		return "", ctx.Err()
	case ctx.Err() != nil:
		return "", fmt.Errorf("%s did not finish upgrading terma to %s in time (%w); %s", m.Name, r.To, ctx.Err(), logNote(r.Log))
	case ran != nil && busy(log):
		return "", fmt.Errorf("%s could not upgrade terma to %s (%w): %w", m.Name, r.To, ran, ErrBusy)
	case ran != nil:
		return "", fmt.Errorf("%s could not upgrade terma to %s (%w); %s", m.Name, r.To, ran, logNote(r.Log))
	case err != nil:
		return "", fmt.Errorf("%s upgraded terma, but %s does not run (%w); %s", m.Name, m.Terma, err, logNote(r.Log))
	}
	return "", fmt.Errorf("%s left terma at %s, not %s: %w", m.Name, got, r.To, ErrNotOffered)
}

func (m Manager) backgroundEnv(environ []string, refreshTaps bool) []string {
	environ = append(environ,
		"HOMEBREW_NO_ASK=1",
		"HOMEBREW_NO_INSTALL_CLEANUP=1", "HOMEBREW_NO_INSTALLED_DEPENDENTS_CHECK=1",
		"HOMEBREW_NO_ENV_HINTS=1", "HOMEBREW_NO_UPDATE_REPORT_NEW=1")
	if refreshTaps {
		environ = append(environ, "HOMEBREW_AUTO_UPDATE_SECS=0")
	}
	return environ
}

func envValue(environ []string, key string) string {
	value := ""
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			value = v
		}
	}
	return value
}

func openLog(path string) *os.File {
	if path == "" || os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return nil
	}
	_ = os.Rename(path, path+".1")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil
	}
	return f
}

func logWriter(f *os.File) io.Writer {
	if f == nil {
		return nil
	}
	return f
}

var busyMarks = []string{"has already locked", "process is already running"}

const busyTail = 64 << 10

func busy(log *os.File) bool {
	if log == nil {
		return false
	}
	info, err := log.Stat()
	if err != nil {
		return false
	}
	from := max(info.Size()-busyTail, 0)
	tail := make([]byte, info.Size()-from)
	n, _ := log.ReadAt(tail, from)
	return slices.ContainsFunc(busyMarks, func(mark string) bool { return bytes.Contains(tail[:n], []byte(mark)) })
}

func RunDetached(ctx context.Context, out io.Writer, env []string, argv ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	argv = scoped(runtime.GOOS, func(k string) string { return envValue(env, k) }, exec.LookPath, scopeWorks(ctx, env), argv)
	if err := ctx.Err(); err != nil {
		return err
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Env, c.Stdout, c.Stderr = env, out, out
	c.WaitDelay = time.Second
	procinfo.Detach(c)
	if err := c.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			_ = procinfo.KillGroup(c.Process)
			<-done
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", ctx.Err(), errLeftRunning)
	}
}

func scopeWorks(ctx context.Context, env []string) func(argv ...string) bool {
	return func(argv ...string) bool {
		_, err := probe(context.WithoutCancel(ctx), env, argv...)
		return err == nil
	}
}

func scoped(goos string, getenv func(string) string, lookPath func(string) (string, error), works func(argv ...string) bool, argv []string) []string {
	if goos != "linux" || getenv("INVOCATION_ID") == "" {
		return argv
	}
	run, err := lookPath("systemd-run")
	if err != nil {
		return argv
	}
	scope := []string{run, "--user", "--scope", "--quiet", "--collect", "--"}
	if !works(append(slices.Clone(scope), "true")...) {
		return argv
	}
	return append(scope, argv...)
}

func InstalledVersion(ctx context.Context, path string) (string, error) {
	return versionOf(ctx, os.Environ(), path)
}

func versionOf(ctx context.Context, env []string, path string) (string, error) {
	got, err := probe(ctx, env, path, "version")
	if err != nil {
		return "", err
	}
	name, version, _ := strings.Cut(got, " ")
	version, _, _ = strings.Cut(version, " ")
	if name != BinaryName || !IsRelease(version) {
		return "", fmt.Errorf("%s version printed %q", path, got)
	}
	return version, nil
}

func probe(ctx context.Context, env []string, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Env, c.Stdout, c.Stderr = env, &stdout, &stderr
	c.WaitDelay = time.Second
	if err := c.Run(); err != nil {
		if why, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); why != "" {
			return "", fmt.Errorf("%w: %s", err, why)
		}
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}
