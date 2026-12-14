package daemon

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

const RetryAfter = time.Minute

func Stop(dir string) {
	pid := relayPID(dir)
	if pid == 0 {
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	if proc.Signal(syscall.SIGTERM) != nil {
		if config.WriteFileAtomicNoSync(filepath.Join(dir, StopFile), []byte(strconv.Itoa(pid)+"\n"), 0o600) != nil {
			return
		}
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err == nil {
			unlock()
			return
		}
		if now := recordedPID(dir); flock.IsBusy(err) && now > 1 && now != pid {
			return
		}
	}
}

const lockSettle = 25 * time.Millisecond

var settle = func() { time.Sleep(lockSettle) }

func relayPID(dir string) int {
	info, ok := settledRelay(dir)
	if !ok {
		return 0
	}
	return info.PID
}

func settledRelay(dir string) (RunInfo, bool) {
	info := recordedRelay(dir)
	if info.PID <= 1 || !Running(dir) {
		return RunInfo{}, false
	}
	settle()
	if !Running(dir) {
		return RunInfo{}, false
	}
	now := recordedRelay(dir)
	if now.PID != info.PID {
		return RunInfo{}, false
	}
	return now, true
}

func recordedPID(dir string) int { return recordedRelay(dir).PID }

func recordedRelay(dir string) RunInfo {
	data, err := os.ReadFile(filepath.Join(dir, RunFile))
	if err != nil {
		return RunInfo{}
	}
	var info RunInfo
	if json.Unmarshal(data, &info) != nil {
		return RunInfo{}
	}
	return info
}

func Spawn(stateDir, version string) { SpawnFrom("", stateDir, version) }

func SpawnFrom(exe, stateDir, version string) {
	dir := claim.Dir(stateDir)
	unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
	if flock.IsBusy(err) {
		supersede(exe, stateDir, version)
	}
	if err != nil {
		return
	}
	unlock()
	if info, err := os.Stat(filepath.Join(dir, ErrorFile)); err == nil && time.Since(info.ModTime()) < RetryAfter {
		return
	}
	if start(dir, exe) != nil {
		return
	}
	addr := Addr(dir)
	for deadline := time.Now().Add(StartWait); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond); err == nil {
			_ = conn.Close()
			return
		}
	}
}

func Supersede(stateDir, version string) { supersede("", stateDir, version) }

func supersede(exe, stateDir, version string) {
	if running, ok := RunningRelay(claim.Dir(stateDir)); ok {
		supersedeRelay(exe, stateDir, version, running)
	}
}

func supersedeRelay(exe, stateDir, version string, running RunInfo) {
	dir := claim.Dir(stateDir)
	if running.Routing && !selfupdate.Newer(running.Version, version) {
		return
	}
	service := running.Launch == LaunchService
	ours := serviceRunsThis(stateDir, exe)
	if service && !ours {
		return
	}
	_ = config.WriteFileAtomicNoSync(filepath.Join(dir, ReplaceFile), []byte(strconv.Itoa(running.PID)+"\n"), 0o600)
	if !service && (!ours || !serviceWaiting(dir)) {
		askToFollow(dir)
		follow(dir, exe)
	}
}

var GateStopWait = 15 * time.Second

var restartRelay = Spawn

func EnsureRoutingRelay(stateDir, version string) error {
	if stateDir == "" {
		return nil
	}
	dir := claim.Dir(stateDir)
	if preRoutingGone(dir) {
		return nil
	}
	Supersede(stateDir, version)
	if awaitPreRoutingGone(dir, GateStopWait) {
		return nil
	}
	if info, ok := settledRelay(dir); ok && !info.Routing && info.PID != os.Getpid() {
		pid := info.PID
		if proc, err := os.FindProcess(pid); err == nil {
			if proc.Signal(syscall.SIGTERM) != nil {
				_ = config.WriteFileAtomicNoSync(filepath.Join(dir, StopFile), []byte(strconv.Itoa(pid)+"\n"), 0o600)
			}
			if awaitPreRoutingGone(dir, GateStopWait) {
				return nil
			}
		}
	}
	if preRoutingGone(dir) {
		return nil
	}
	return errors.New("a pre-routing relay is still running and must stop before activating project routing")
}

func WithRoutingRelayGate(stateDir, version string, fn func() error) error {
	if stateDir == "" {
		return fn()
	}
	dir := claim.Dir(stateDir)
	stoppedRelay := Running(dir)
	for range 2 {
		if err := EnsureRoutingRelay(stateDir, version); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err == nil {
			return runUnderRelayGate(stateDir, version, dir, unlock, stoppedRelay, fn)
		}
		if !flock.IsBusy(err) {
			return err
		}
		stoppedRelay = true
		if unlock, ok := stopAndLock(dir, GateStopWait); ok {
			return runUnderRelayGate(stateDir, version, dir, unlock, stoppedRelay, fn)
		}
	}
	if !preRoutingGone(dir) {
		return errors.New("a pre-routing relay is still running and must stop before activating project routing")
	}
	return errors.New("the running relay did not release its lock in time; retry once it stops")
}

func runUnderRelayGate(stateDir, version, dir string, unlock func(), stoppedRelay bool, fn func() error) error {
	defer func() {
		unlock()
		if stoppedRelay {
			restartRelay(stateDir, version)
		}
	}()
	_ = os.Remove(filepath.Join(dir, RunFile))
	_, _ = relay.PurgeOldOutbox(filepath.Join(dir, relay.OutboxDir), time.Now())
	return fn()
}

func stopAndLock(dir string, wait time.Duration) (func(), bool) {
	signaled := 0
	for deadline := time.Now().Add(wait); ; time.Sleep(10 * time.Millisecond) {
		if unlock, err := flock.TryLock(filepath.Join(dir, LockFile)); err == nil {
			return unlock, true
		}
		if pid := relayPID(dir); pid > 1 && pid != os.Getpid() && pid != signaled {
			signaled = pid
			if proc, err := os.FindProcess(pid); err == nil {
				if proc.Signal(syscall.SIGTERM) != nil {
					_ = config.WriteFileAtomicNoSync(filepath.Join(dir, StopFile), []byte(strconv.Itoa(pid)+"\n"), 0o600)
				}
			}
		}
		if time.Now().After(deadline) {
			return nil, false
		}
	}
}

func preRoutingGone(dir string) bool {
	if !Running(dir) {
		return true
	}
	info, ok := RunningRelay(dir)
	return ok && info.Routing
}

func awaitPreRoutingGone(dir string, wait time.Duration) bool {
	for deadline := time.Now().Add(wait); ; time.Sleep(25 * time.Millisecond) {
		if preRoutingGone(dir) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

func serviceWaiting(dir string) bool { return lockHeld(dir, ServiceWaitFile) }

func Waiting(dir string) bool { return serviceWaiting(dir) || lockHeld(dir, FollowLockFile) }

func lockHeld(dir, name string) bool {
	unlock, err := flock.TryLock(filepath.Join(dir, name))
	if err == nil {
		unlock()
	}
	return flock.IsBusy(err)
}

var follow = func(dir, exe string) {
	unlock, err := flock.TryLock(filepath.Join(dir, FollowLockFile))
	if err != nil {
		return
	}
	unlock()
	_ = start(dir, exe, "--follow")
}

var serviceRunsThis = func(stateDir, exe string) bool { return checkServiceOf(stateDir, exe).Current }

var start = func(dir, exe string, args ...string) error {
	var err error
	if exe == "" {
		exe, err = os.Executable()
	}
	if err != nil || testing.Testing() {
		return errors.New("relay: no terma binary to start")
	}
	proc := spawnCommand(exe, dir, args...)
	procinfo.Detach(proc)
	out := openDaemonLog(dir)
	if out != nil {
		proc.Stdout, proc.Stderr = out, out
	}
	err = proc.Start()
	if out != nil {
		_ = out.Close()
	}
	if err != nil {
		return err
	}
	return proc.Process.Release()
}

func spawnCommand(exe, dir string, args ...string) *exec.Cmd {
	proc := exec.Command(exe, append([]string{"relay", "run", "--quiet", "--launch", "hook"}, args...)...)
	if env, ok := RecordedEnv(dir); ok {
		proc.Env = withRelayEnv(os.Environ(), env)
	}
	proc.Stdin, proc.Stdout, proc.Stderr = nil, nil, nil
	return proc
}

const StartWait = time.Second

const ServiceStartWait = 5 * time.Second

func AwaitRelay(dir string, wait time.Duration) bool {
	addr := Addr(dir)
	for deadline := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		if Running(dir) {
			if conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond); err == nil {
				_ = conn.Close()
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

func RespawnFrom(exe, stateDir, version string) {
	dir := claim.Dir(stateDir)
	if running, ok := RunningRelay(dir); ok {
		supersedeRelay(exe, stateDir, version, running)
		return
	}
	if !serviceRunsThis(stateDir, exe) || !serviceWaiting(dir) {
		askToFollow(dir)
		follow(dir, exe)
	}
}
