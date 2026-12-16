package history

import (
	"context"
	"sync"
	"time"
)

func (t *throttleTracker) deferWait(wait time.Duration) bool {
	return t.infinite && (wait >= keepaliveInterval || t.attempt > shortRetryAttempts)
}

type projectWaitKey struct{}
type projectWaits struct {
	mu     sync.Mutex
	until  time.Time
	phase  string
	status int
}

func deferProjectWait(ctx context.Context, wait time.Duration, phase string, status int) bool {
	w, ok := ctx.Value(projectWaitKey{}).(*projectWaits)
	if !ok {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if until := time.Now().Add(wait); until.After(w.until) {
		w.until, w.phase, w.status = until, phase, status
	}
	return true
}

func (w *projectWaits) finish(ctx context.Context, t *Transport) error {
	if delay := time.Until(w.until); delay > 0 {
		return t.Keepalive.sleep(ctx, delay, w.phase, w.status, t.sleep)
	}
	return nil
}
