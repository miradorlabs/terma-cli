package notifications

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentTakesShowARunOnce(t *testing.T) {
	for range 20 {
		dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
		Take(dir, s, acct, at)
		if err := Deliver(dir, s, acct, []Notification{score("run", 70, nil, time.Hour)}); err != nil {
			t.Fatal(err)
		}
		var shown atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if _, ok := Take(dir, s, acct, at); ok {
					shown.Add(1)
				}
			})
		}
		wg.Wait()
		if n := shown.Load(); n != 1 {
			t.Fatalf("run shown %d times, want 1", n)
		}
	}
}
