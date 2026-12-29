package spool

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

const (
	turnPlaces = 2
	turnPoll   = 50 * time.Millisecond
)

func (s *Spool) TakeTurn(ctx context.Context, sender string) (done func(), err error) {
	delivery := filepath.Join(s.dir, deliveryLockFile)
	unlock, err := flock.TryLock(delivery)
	if flock.IsBusy(err) {
		leave, placeErr := s.waitingPlace(sender)
		if flock.IsBusy(placeErr) {
			return nil, nil
		}
		if placeErr != nil {
			return nil, placeErr
		}
		defer leave()
		for flock.IsBusy(err) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(turnPoll):
			}
			unlock, err = flock.TryLock(delivery)
		}
	}
	if err != nil {
		return nil, err
	}
	s.turn = true
	return func() {
		s.turn = false
		unlock()
	}, nil
}

func (s *Spool) waitingPlace(sender string) (leave func(), err error) {
	sum := sha256.Sum256([]byte(sender))
	for i := range turnPlaces {
		leave, err = flock.TryLock(filepath.Join(s.dir, fmt.Sprintf("next-%x-%d.lock", sum[:8], i)))
		if !flock.IsBusy(err) {
			break
		}
	}
	return leave, err
}
