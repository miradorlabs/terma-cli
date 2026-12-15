package history

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestHeartbeatBeatsUntilStoppedAndYieldsToRealWaits(t *testing.T) {
	var mu sync.Mutex
	var events []RetryWaitEvent
	k := NewKeepalive(func(ev RetryWaitEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, 40*time.Millisecond)
	stop := k.Heartbeat(context.Background(), RetryPhaseDiscover)
	time.Sleep(300 * time.Millisecond)
	stop()
	stop()
	mu.Lock()
	n := len(events)
	mu.Unlock()
	if n < 3 {
		t.Fatalf("heartbeats = %d in 300ms at a 40ms interval, want at least 3", n)
	}
	for _, ev := range events {
		if ev.Phase != RetryPhaseDiscover || ev.Status != 0 {
			t.Fatalf("heartbeat = %+v, want a status-0 %s beat", ev, RetryPhaseDiscover)
		}
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(events) != n {
		t.Fatalf("a heartbeat was emitted after stop")
	}
}

func TestHeartbeatStaysQuietWhileProgressFlows(t *testing.T) {
	var mu sync.Mutex
	beats := 0
	k := NewKeepalive(func(RetryWaitEvent) {
		mu.Lock()
		beats++
		mu.Unlock()
	}, 80*time.Millisecond)
	stop := k.Heartbeat(context.Background(), RetryPhaseDiscover)
	for range 20 {
		k.Mark()
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	mu.Lock()
	defer mu.Unlock()
	if beats != 0 {
		t.Fatalf("heartbeats = %d while progress was reported every 10ms", beats)
	}
}

func TestHeartbeatOnNilKeepaliveIsANoop(t *testing.T) {
	var k *Keepalive
	k.Heartbeat(context.Background(), RetryPhaseDiscover)()
}
