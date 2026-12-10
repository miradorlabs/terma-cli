package auth

import (
	"errors"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

var ErrRotationHeld = errors.New("another terma process renewed this sign-in and has not saved it yet; try again shortly")

func (tx *Tx) HoldRotation(refreshToken string) (release func(), err error) {
	path := filepath.Join(tx.dir, "refresh-"+tokenHash(refreshToken)[:16]+".lock")
	unlock, err := flock.TryLock(path)
	switch {
	case err == nil:
		return func() { flock.Remove(path, unlock) }, nil
	case flock.IsBusy(err):
		return nil, ErrRotationHeld
	default:
		return nil, err
	}
}
