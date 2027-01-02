package daemon

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

const (
	AddrFile        = "addr"
	LockFile        = "daemon.lock"
	RoutingLockFile = "routing.lock"
	StatsFile       = "stats.json"
	PrevStatsFile   = "stats-prev.json"
	ErrorFile       = "last-error"
	StopFile        = "stop"
	ReplaceFile     = "replace"
	FollowLockFile  = "follower.lock"
	FollowAskedFile = "follow-asked"
	ServiceWaitFile = "service-wait.lock"
	NoServiceFile   = "no-service"
	EnvFile         = "env.json"
	RunFile         = "daemon.json"
)

func Dir(stateDir string) (string, error) {
	dir := claim.Dir(stateDir)
	return dir, os.MkdirAll(dir, 0o700)
}

func Addr(dir string) string {
	if a := savedAddr(dir); a != "" && CheckAddr(a) == nil {
		return a
	}
	return claim.DefaultAddr
}

func AddrDamaged(dir string) bool {
	a := savedAddr(dir)
	return a != "" && CheckAddr(a) != nil
}

func savedAddr(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, AddrFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func CheckAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("want host:port (%w)", err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("the relay listens on a loopback address, such as 127.0.0.1:4319")
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return errors.New("want a port from 1 to 65535")
	}
	return nil
}

func Token(stateDir string) (string, error) {
	data, err := os.ReadFile(claim.TokenPath(stateDir))
	if err != nil {
		return "", errors.New("the relay is not set up on this machine — run `terma setup`")
	}
	return strings.TrimSpace(string(data)), nil
}

func Running(dir string) bool {
	unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
	if err == nil {
		unlock()
	}
	return flock.IsBusy(err)
}

func Squatted(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
