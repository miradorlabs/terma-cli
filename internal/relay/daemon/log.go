package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

const LogFile = "activity.log"

const DaemonLogFile = service.DaemonLogFile

const maxLog = 1 << 20

type Log struct {
	path string
	mu   sync.Mutex
	f    *os.File
	size int64
}

func NewLog(dir string) *Log { return &Log{path: filepath.Join(dir, LogFile)} }

func (l *Log) Printf(format string, args ...any) {
	if l == nil {
		return
	}
	line := time.Now().UTC().Format(time.RFC3339) + " " + fmt.Sprintf(format, args...) + "\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil && !l.open() {
		return
	}
	n, _ := l.f.WriteString(line)
	l.size += int64(n)
	if l.size >= maxLog {
		_ = l.f.Close()
		l.f = nil
		_ = os.Rename(l.path, l.path+".1")
	}
}

func (l *Log) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
}

func (l *Log) open() bool {
	if info, err := os.Stat(l.path); err == nil && info.Size() >= maxLog {
		_ = os.Rename(l.path, l.path+".1")
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return false
	}
	l.f, l.size = f, info.Size()
	return true
}

func openDaemonLog(dir string) *os.File {
	path := filepath.Join(dir, DaemonLogFile)
	if info, err := os.Stat(path); err == nil && info.Size() >= maxLog {
		_ = os.Truncate(path, 0)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	return f
}
