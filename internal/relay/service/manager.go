package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const SuperviseLock = "supervisor.lock"

const DaemonLogFile = "daemon.log"

type Manager struct {
	Name            string
	Exe             string
	RelayDir        string
	Env             map[string]string
	StopRelay       func()
	StartSupervisor func() error
}

func Label(stateDir, defaultDir string) string {
	name := "ai.terma.relay"
	if defaultDir == "" || filepath.Clean(stateDir) != filepath.Clean(defaultDir) {
		sum := sha256.Sum256([]byte(filepath.Clean(stateDir)))
		name += "." + hex.EncodeToString(sum[:])[:10]
	}
	return name
}

func Supported() bool {
	switch runtime.GOOS {
	case "darwin", "linux", "windows":
		return true
	}
	return false
}

func Unavailable() bool {
	return runtime.GOOS == "linux" && !systemdRuns("/run/systemd/system")
}

func systemdRuns(booted string) bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	_, err := os.Stat(booted)
	return err == nil
}

func errUnsupported() error {
	return fmt.Errorf("a relay service is not supported on %s; hooks start the relay on demand", runtime.GOOS)
}

func (m Manager) Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "LaunchAgents", m.Name+".plist"), nil
	case "linux":
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		return filepath.Join(base, "systemd", "user", m.Name+".service"), nil
	case "windows":
		return filepath.Join(m.RelayDir, m.Name+".vbs"), nil
	}
	return "", errUnsupported()
}

func (m Manager) Installed() (string, bool) {
	path, err := m.Path()
	if err != nil {
		return "", false
	}
	_, err = os.Stat(path)
	return path, err == nil
}

func (m Manager) Definition() (string, error) {
	switch runtime.GOOS {
	case "darwin":
		return Launchd(m.Name, m.Exe, filepath.Join(m.RelayDir, DaemonLogFile), m.Env), nil
	case "linux":
		return Systemd(m.Exe, m.Env), nil
	case "windows":
		return Windows(m.Exe, m.Env), nil
	}
	return "", errUnsupported()
}

func (m Manager) Current() bool {
	path, err := m.Path()
	if err != nil {
		return false
	}
	have, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	want, err := m.Definition()
	if err != nil {
		return false
	}
	if string(have) == want {
		return true
	}
	exe, ok := m.installedExe(string(have))
	return ok && sameFile(exe, m.Exe)
}

func (m Manager) installedExe(have string) (string, bool) {
	const mark = "TERMAEXEPLACEHOLDER"
	o := m
	o.Exe = mark
	tmpl, err := o.Definition()
	if err != nil || !strings.Contains(tmpl, mark) {
		return "", false
	}
	pieces := strings.Split(tmpl, mark)
	for i, p := range pieces {
		pieces[i] = regexp.QuoteMeta(p)
	}
	match := regexp.MustCompile("^" + strings.Join(pieces, "(.+?)") + "$").FindStringSubmatch(have)
	if match == nil {
		return "", false
	}
	raw := match[1]
	unquoted, _ := strconv.Unquote(`"` + raw + `"`)
	for _, exe := range []string{raw, html.UnescapeString(raw), unquoted, strings.ReplaceAll(raw, `""`, `"`)} {
		if exe == "" {
			continue
		}
		o.Exe = exe
		if def, err := o.Definition(); err == nil && def == have {
			return exe, true
		}
	}
	return "", false
}

func sameFile(a, b string) bool {
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	return err == nil && os.SameFile(ia, ib)
}

func (m Manager) Install(ctx context.Context) (string, error) {
	if !Supported() {
		return "", errUnsupported()
	}
	path, err := m.Path()
	if err != nil {
		return "", err
	}
	if m.StopRelay != nil {
		m.StopRelay()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	def, err := m.Definition()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "darwin":
		if err := config.WriteFileAtomic(path, []byte(def), 0o644); err != nil {
			return "", err
		}
		var lastErr error
		for _, domain := range launchdDomains() {
			wait := time.Duration(0)
			if _, err := runFor(ctx, stopTimeout, "launchctl", "bootout", domain+"/"+m.Name); err == nil {
				wait = bootoutWait
			}
			out, err := bootstrap(ctx, domain, path, wait)
			if err == nil {
				return path, nil
			}
			lastErr = fmt.Errorf("launchctl bootstrap %s: %w: %s", domain, err, out)
		}
		return "", lastErr
	case "linux":
		if err := config.WriteFileAtomic(path, []byte(def), 0o644); err != nil {
			return "", err
		}
		if out, err := systemctl(ctx, "daemon-reload"); err != nil {
			return "", fmt.Errorf("systemctl --user daemon-reload: %w: %s", err, out)
		}
		if out, err := systemctl(ctx, "enable", m.Name+".service"); err != nil {
			return "", fmt.Errorf("systemctl --user enable: %w: %s", err, out)
		}
		if out, err := systemctl(ctx, "restart", m.Name+".service"); err != nil {
			return "", fmt.Errorf("systemctl --user restart: %w: %s", err, out)
		}
		return path, nil
	case "windows":
		if err := m.installWindows(path); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", errors.New("unsupported")
}

func (m Manager) Start(ctx context.Context) error { return m.start(ctx, false) }

func (m Manager) Restart(ctx context.Context) error { return m.start(ctx, true) }

func (m Manager) start(ctx context.Context, stopped bool) error {
	path, ok := m.Installed()
	if !ok {
		return errors.New("the relay service is not installed")
	}
	switch runtime.GOOS {
	case "darwin":
		var lastErr error
		for _, domain := range launchdDomains() {
			if _, err := run(ctx, "launchctl", "kickstart", domain+"/"+m.Name); err == nil {
				return nil
			}
		}
		for _, domain := range launchdDomains() {
			out, err := run(ctx, "launchctl", "bootstrap", domain, path)
			if err == nil {
				return nil
			}
			lastErr = fmt.Errorf("launchctl bootstrap %s: %w: %s", domain, err, out)
		}
		return lastErr
	case "linux":
		if _, err := systemctl(ctx, "is-active", "--quiet", m.Name+".service"); err == nil && !stopped {
			return nil
		}
		if out, err := systemctl(ctx, "restart", m.Name+".service"); err != nil {
			return fmt.Errorf("systemctl --user restart: %w: %s", err, out)
		}
		return nil
	case "windows":
		return m.startWindows()
	}
	return errUnsupported()
}

func (m Manager) Remove(ctx context.Context) (bool, error) {
	path, err := m.Path()
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return false, nil
	}
	switch runtime.GOOS {
	case "darwin":
		for _, domain := range launchdDomains() {
			_, _ = runFor(ctx, stopTimeout, "launchctl", "bootout", domain+"/"+m.Name)
		}
	case "linux":
		_, _ = systemctl(ctx, "disable", "--now", m.Name+".service")
	case "windows":
		return true, m.removeWindows(path)
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	if runtime.GOOS == "linux" {
		_, _ = systemctl(ctx, "daemon-reload")
	}
	return true, nil
}

const (
	commandTimeout = 20 * time.Second
	stopTimeout    = RestartWait
)

var command = func(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	return runFor(ctx, commandTimeout, name, args...)
}

func runFor(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return command(ctx, name, args...)
}

func systemctl(ctx context.Context, args ...string) (string, error) {
	timeout := commandTimeout
	if slices.Contains(args, "restart") || slices.Contains(args, "stop") || slices.Contains(args, "--now") {
		timeout = stopTimeout
	}
	return runFor(ctx, timeout, "systemctl", append([]string{"--user"}, args...)...)
}

const bootoutWait = RestartWait

func bootstrap(ctx context.Context, domain, path string, wait time.Duration) (string, error) {
	deadline := time.Now().Add(wait)
	for {
		out, err := run(ctx, "launchctl", "bootstrap", domain, path)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 5 || time.Now().After(deadline) || ctx.Err() != nil {
			return out, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func launchdDomains() []string {
	uid := strconv.Itoa(os.Getuid())
	return []string{"gui/" + uid, "user/" + uid}
}
