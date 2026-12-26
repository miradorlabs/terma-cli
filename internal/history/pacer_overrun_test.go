package history

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSlowFinalRecheckReReservesInsteadOfSharingASlot(t *testing.T) {
	t.Parallel()
	checkPacedUploads(t, 2)
}

func TestSlotOverrunsAreBoundedSoSlowChecksStillPost(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := drainServer(t, func(*http.Request, []byte) { posts.Add(1) })
	const pace = 20 * time.Millisecond
	body := make([]byte, 2_000)
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: int64(len(body)) * int64(time.Second) / int64(pace)}
	p := tr.NewRoutePacer()
	var checks atomic.Int32
	slow := func(context.Context) error {
		checks.Add(1)
		time.Sleep(2 * pace)
		return nil
	}
	var wg sync.WaitGroup
	var slowDone atomic.Bool
	wg.Go(func() {
		if err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: body, BeforeAttempt: slow}); err != nil {
			t.Error(err)
		}
		slowDone.Store(true)
	})
	wg.Go(func() {
		for !slowDone.Load() {
			if err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: body}); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Wait()
	if got := checks.Load(); got < 2 || got > 2*(maxSlotOverruns+1) {
		t.Fatalf("slow worker ran %d checks, want at most %d before it posts anyway", got, 2*(maxSlotOverruns+1))
	}
}
