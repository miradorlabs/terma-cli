package daemon

import (
	"context"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay"
)

var replacedMaxWait = relay.DefaultHold

var followSlack = 30 * time.Second

var followWaiting = func() {}

const (
	lockPoll   = 250 * time.Millisecond
	followPoll = 25 * time.Millisecond
)

const routingLockWait = time.Second

func lock(ctx context.Context, dir string, poll time.Duration, marker string) (unlock func(), busy bool, err error) {
	path := filepath.Join(dir, LockFile)
	unlock, err = flock.TryLock(path)
	var unmark func()
	defer func() {
		if unmark != nil {
			unmark()
		}
	}()
	for poll > 0 && flock.IsBusy(err) {
		if marker != "" && unmark == nil {
			if u, err := flock.TryLock(filepath.Join(dir, marker)); err == nil {
				unmark = u
			}
		}
		select {
		case <-ctx.Done():
			return nil, false, nil
		case <-time.After(poll):
		}
		unlock, err = flock.TryLock(path)
	}
	if flock.IsBusy(err) {
		return nil, true, nil
	}
	return unlock, false, err
}
