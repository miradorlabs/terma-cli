package daemon

import (
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
)

func askToFollow(dir string) {
	_ = config.WriteFileAtomicNoSync(filepath.Join(dir, FollowAskedFile), []byte(strconv.FormatUint(rand.Uint64(), 16)+"\n"), 0o600)
}

func followAsked(dir string) string {
	data, _ := os.ReadFile(filepath.Join(dir, FollowAskedFile))
	return string(data)
}

var followGaveUp = func() {}

func followTurn(ctx context.Context, dir string) (func(), bool, error) {
	followLock := filepath.Join(dir, FollowLockFile)
	unfollow, err := flock.TryLock(followLock)
	if err != nil {
		return nil, true, nil
	}
	asked := followAsked(dir)
	deadline := time.Now().Add(replacedMaxWait + followSlack)
	followWaiting()
	for {
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if !flock.IsBusy(err) {
			unfollow()
			return unlock, false, err
		}
		if now := followAsked(dir); now != asked {
			asked, deadline = now, time.Now().Add(replacedMaxWait+followSlack)
		}
		if ctx.Err() == nil && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
			case <-time.After(followPoll):
			}
			continue
		}
		unfollow()
		followGaveUp()
		now := followAsked(dir)
		if ctx.Err() != nil || now == asked {
			return nil, false, nil
		}
		if unfollow, err = flock.TryLock(followLock); err != nil {
			return nil, true, nil
		}
		asked, deadline = now, time.Now().Add(replacedMaxWait+followSlack)
	}
}
