package flock

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const fileMode = 0o600

const (
	pollMin     = 100 * time.Microsecond
	fastPollMax = time.Millisecond
	PollMax     = 10 * time.Millisecond
)

type lockWait struct {
	timer  *time.Timer
	delay  time.Duration
	waited time.Duration
}

func (w *lockWait) pause(ctx context.Context) error {
	if w.timer == nil {
		w.delay = pollMin
		w.timer = time.NewTimer(w.delay)
	} else {
		limit := fastPollMax
		if w.waited >= 250*time.Millisecond {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 2*PollMax {
				limit = PollMax
			}
		}
		w.delay = min(w.delay*2, limit)
		w.timer.Reset(w.delay)
	}
	select {
	case <-ctx.Done():
		w.timer.Stop()
		return ctx.Err()
	case <-w.timer.C:
		w.waited += w.delay
		return nil
	}
}

func Lock(ctx context.Context, path string) (unlock func(), err error) {
	return lock(ctx, path)
}

func TryLock(path string) (unlock func(), err error) {
	return tryLock(path)
}

func Held(path string) bool {
	return heldElsewhere(path)
}

func IsBusy(err error) bool {
	return isBusy(err)
}

func Locked(path string, wait time.Duration, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	unlock, err := Lock(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer func() {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			Remove(path+".lock", unlock)
		} else {
			unlock()
		}
	}()
	return fn()
}

func Remove(path string, unlock func()) {
	if runtime.GOOS != "windows" {
		_ = os.Remove(path)
		unlock()
		return
	}
	unlock()
	_ = os.Remove(path)
}
