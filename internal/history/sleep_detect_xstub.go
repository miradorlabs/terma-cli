package history

import (
	"context"
	"time"
)

func sleepWallAware(ctx context.Context, d time.Duration, _ func() time.Time, _ func()) error {
	return sleepContext(ctx, d)
}
