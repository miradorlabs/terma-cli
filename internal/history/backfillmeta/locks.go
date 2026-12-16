package backfillmeta

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

var (
	ErrBusy  = errors.New("another history upload holds this profile")
	ErrYield = errors.New("a foreground history upload wants this profile")
)

type Waits struct {
	Intent time.Duration
	Lock   time.Duration
}

func DefaultWaits() Waits {
	return Waits{Intent: 500 * time.Millisecond, Lock: 10 * time.Second}
}

func AcquireForeground(ctx context.Context, stateDir, account, profile string, w Waits) (func(), error) {
	root, err := ensureRoot(stateDir, account, profile)
	if err != nil {
		return nil, err
	}
	releaseIntent, err := lockWithin(ctx, filepath.Join(root, IntentFile), w.Intent)
	if err != nil {
		return nil, err
	}
	lockPath := filepath.Join(root, LockFile)
	releaseLock, err := flock.TryLock(lockPath)
	if err == nil {
		return both(releaseLock, releaseIntent), nil
	}
	if !flock.IsBusy(err) {
		releaseIntent()
		return nil, err
	}
	if !JobExists(stateDir, account, profile) {
		releaseIntent()
		return nil, ErrBusy
	}
	releaseLock, err = lockWithin(ctx, lockPath, w.Lock)
	if err != nil {
		releaseIntent()
		return nil, err
	}
	return both(releaseLock, releaseIntent), nil
}

func lockWithin(ctx context.Context, path string, wait time.Duration) (func(), error) {
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	release, err := flock.Lock(wctx, path)
	if err == nil {
		return release, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, ErrBusy
	}
	return nil, err
}

func both(first, second func()) func() {
	return func() {
		first()
		second()
	}
}

var intentProbe sync.Mutex

func IntentBusy(stateDir, account, profile string) bool {
	root, err := Root(stateDir, account, profile)
	if err != nil {
		return false
	}
	intentProbe.Lock()
	defer intentProbe.Unlock()
	return busyAt(filepath.Join(root, IntentFile))
}

func LockBusy(stateDir, account, profile string) bool {
	root, err := Root(stateDir, account, profile)
	if err != nil {
		return false
	}
	return busyAt(filepath.Join(root, LockFile))
}

func (j Job) CheckReady(stateDir string, check func(Job) error) error {
	if IntentBusy(stateDir, j.Account, j.Profile) || LockBusy(stateDir, j.Account, j.Profile) {
		return ErrBusy
	}
	if check != nil {
		return check(j)
	}
	return nil
}

func busyAt(path string) bool {
	release, err := flock.TryLock(path)
	if err != nil {
		return flock.IsBusy(err)
	}
	release()
	return false
}

func AcquireBackground(stateDir, account, profile string) (func(), error) {
	root, err := ensureRoot(stateDir, account, profile)
	if err != nil {
		return nil, err
	}
	intent := filepath.Join(root, IntentFile)
	if busyAt(intent) {
		return nil, ErrYield
	}
	release, err := flock.TryLock(filepath.Join(root, LockFile))
	if err != nil {
		if flock.IsBusy(err) {
			return nil, ErrBusy
		}
		return nil, err
	}
	if busyAt(intent) {
		release()
		return nil, ErrYield
	}
	return release, nil
}
