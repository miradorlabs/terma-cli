package spool

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const retryFile = "retry.json"

type retryWindow struct {
	Next int64 `json:"next"`
	Wait int64 `json:"wait"`
}

func (s *Spool) loadRetryWindows() map[string]retryWindow {
	windows := map[string]retryWindow{}
	data, err := os.ReadFile(filepath.Join(s.dir, retryFile))
	if err != nil {
		return windows
	}
	_ = json.Unmarshal(data, &windows)
	return windows
}

func (s *Spool) saveRetryWindows(windows map[string]retryWindow, now time.Time) {
	for dest, w := range windows {
		if now.Sub(time.Unix(w.Next, 0)) > MaxAge {
			delete(windows, dest)
		}
	}
	path := filepath.Join(s.dir, retryFile)
	if len(windows) == 0 {
		_ = os.Remove(path)
		return
	}
	data, err := json.Marshal(windows)
	if err != nil {
		return
	}
	_ = config.WriteFileAtomicNoSync(path, data, fileMode)
}

func (s *Spool) RetryAt(dest string) time.Time {
	w, ok := s.loadRetryWindows()[dest]
	if !ok {
		return time.Time{}
	}
	return time.Unix(w.Next, 0)
}

func (s *Spool) DestinationFailed(dest string, now time.Time) time.Time {
	windows := s.loadRetryWindows()
	wait := minBackoff
	if prev := windows[dest].Wait; prev > 0 {
		wait = time.Duration(prev) * time.Second * 2
	}
	wait = min(wait, maxBackoff)
	next := now.Add(wait)
	windows[dest] = retryWindow{Next: next.Unix(), Wait: int64(wait / time.Second)}
	s.saveRetryWindows(windows, now)
	return time.Unix(next.Unix(), 0)
}

func (s *Spool) DestinationDelivered(dest string, now time.Time) {
	windows := s.loadRetryWindows()
	if _, ok := windows[dest]; !ok {
		return
	}
	delete(windows, dest)
	s.saveRetryWindows(windows, now)
}

func (s *Spool) RetryWindows(now time.Time) map[string]time.Time {
	open := map[string]time.Time{}
	for dest, w := range s.loadRetryWindows() {
		if next := time.Unix(w.Next, 0); now.Before(next) {
			open[dest] = next
		}
	}
	return open
}

func (s *Spool) NextAttempt() time.Time {
	next, _ := s.backoff()
	return next
}

func (s *Spool) NextRetry(after time.Time) time.Time {
	next := s.NextAttempt()
	if !after.Before(next) {
		next = time.Time{}
	}
	for _, at := range s.RetryWindows(after) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next
}

func (s *Spool) recordFailure(now time.Time) {
	wait := minBackoff
	if _, prev := s.backoff(); prev > 0 {
		wait = prev * 2
	}
	if wait > maxBackoff {
		wait = maxBackoff
	}
	_ = os.WriteFile(filepath.Join(s.dir, backoffFile),
		[]byte(strconv.FormatInt(now.Add(wait).Unix(), 10)+" "+strconv.FormatInt(int64(wait/time.Second), 10)),
		fileMode)
}

func (s *Spool) backoff() (next time.Time, wait time.Duration) {
	data, err := os.ReadFile(filepath.Join(s.dir, backoffFile))
	if err != nil {
		return time.Time{}, 0
	}
	fields := bytes.Fields(data)
	if len(fields) == 0 {
		return time.Time{}, 0
	}
	unix, err := strconv.ParseInt(string(fields[0]), 10, 64)
	if err != nil {
		return time.Time{}, 0
	}
	next = time.Unix(unix, 0)
	if len(fields) > 1 {
		if secs, err := strconv.ParseInt(string(fields[1]), 10, 64); err == nil {
			wait = time.Duration(secs) * time.Second
		}
	}
	return next, wait
}

func (s *Spool) clearBackoff() {
	_ = os.Remove(filepath.Join(s.dir, backoffFile))
}

func (s *Spool) LastFlush() time.Time {
	data, err := os.ReadFile(filepath.Join(s.dir, lastFlushFile))
	if err != nil {
		return time.Time{}
	}
	unix, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(unix, 0)
}

func (s *Spool) recordFlush(now time.Time) {
	_ = os.WriteFile(filepath.Join(s.dir, lastFlushFile), []byte(strconv.FormatInt(now.Unix(), 10)), fileMode)
}
