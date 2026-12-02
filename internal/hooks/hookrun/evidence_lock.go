package hookrun

import "github.com/miradorlabs/terma-cli/internal/flock"

func LockEvidence(path string) (func(), error) { return flock.TryLock(path) }

func isLockBusy(err error) bool { return flock.IsBusy(err) }
