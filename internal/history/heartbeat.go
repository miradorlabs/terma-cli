package history

import "context"

func (k *Keepalive) Heartbeat(ctx context.Context, phase string) (stop func()) {
	return k.StartHeartbeat(ctx, func() string { return phase })
}
