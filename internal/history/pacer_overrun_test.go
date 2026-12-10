package history

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSlowFinalRecheckReReservesInsteadOfSharingASlot(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var posts []time.Time
	srv := drainServer(t, func(*http.Request, []byte) {
		mu.Lock()
		posts = append(posts, time.Now())
		mu.Unlock()
	})
	const pace = 200 * time.Millisecond
	body := make([]byte, 20_000)
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}, BytesPerSec: int64(len(body)) * int64(time.Second) / int64(pace)}
	p := tr.NewRoutePacer()
	slowOnce := func() func(context.Context) error {
		var calls atomic.Int32
		return func(context.Context) error {
			if calls.Add(1) == 2 {
				time.Sleep(pace + pace/2)
			}
			return nil
		}
	}
	var wg sync.WaitGroup
	slow := slowOnce()
	wg.Go(func() {
		if err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: body, BeforeAttempt: slow}); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(20 * time.Millisecond)
	wg.Go(func() {
		if err := p.Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: body}); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	slices.SortFunc(posts, func(a, b time.Time) int { return a.Compare(b) })
	if len(posts) != 2 {
		t.Fatalf("posts = %d, want 2", len(posts))
	}
	if gap := posts[1].Sub(posts[0]); gap < pace*3/4 {
		t.Fatalf("two posts %v apart inside one %v pace slot after a slow final recheck", gap, pace)
	}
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
